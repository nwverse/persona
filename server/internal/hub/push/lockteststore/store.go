// Package lockteststore persists device lock-test schedules and delivery
// receipts in PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package lockteststore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// Exported alias over an unexported row record keeps JSON tags and
// cross-package field access identical to the migrated internal/db.LockTest
// shape while holding this application package's app-exported-record count at
// zero.
type LockTest = lockTest

type lockTest struct {
	TestID            string     `json:"test_id"`
	DeviceID          string     `json:"device_id"`
	DeviceSessionID   *int64     `json:"device_session_id,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	DueAt             time.Time  `json:"due_at"`
	SentAt            *time.Time `json:"sent_at,omitempty"`
	ReceivedAt        *time.Time `json:"received_at,omitempty"`
	NotificationShown *bool      `json:"notification_shown,omitempty"`
	Status            string     `json:"status"`
}

// Store owns PostgreSQL persistence for the lock_tests table without expanding *db.DB.
type Store struct {
	exec db.Executor
}

// New builds a Store over any db.Executor implementation.
func New(exec db.Executor) *Store {
	if h, ok := exec.(*db.SQLHandle); ok {
		if h == nil {
			return &Store{}
		}
		return &Store{exec: *h}
	}
	return &Store{exec: exec}
}

// NewFromDB wraps database through db.NewExecutor so every statement uses the
// guarded pool, role bulkheads, and manager writer-lease fence.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, or db.Executor, adapts it to a *Store.
// Returns nil when raw cannot provide a lock-test store.
func StoreOf(raw any) *Store {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case *Store:
		return v
	case *db.DB:
		if v == nil {
			return nil
		}
		return NewFromDB(v)
	case db.SQLHandle:
		return New(v)
	case *db.SQLHandle:
		if v == nil {
			return nil
		}
		return New(v)
	}
	if p, ok := raw.(interface{ LockTestStoreHandle() *Store }); ok {
		return p.LockTestStoreHandle()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		return New(exec)
	}
	return nil
}

// Resolve returns raw as a T when raw already implements T, else adapts raw via
// StoreOf and asserts T on the resulting *Store. It preserves custom test fakes
// and wrappers while seamlessly adapting raw *db.DB / db.SQLHandle stores.
func Resolve[T any](raw any) (T, bool) {
	var zero T
	if raw == nil {
		return zero, false
	}
	if direct, ok := raw.(T); ok {
		return direct, true
	}
	if s := StoreOf(raw); s != nil {
		if v, ok := any(s).(T); ok {
			return v, true
		}
	}
	return zero, false
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	if h, ok := s.exec.(*db.SQLHandle); ok {
		if h == nil {
			return nil, db.ErrNilExecutor
		}
		return *h, nil
	}
	return s.exec, nil
}

func (s *Store) CreateLockTest(ctx context.Context, t LockTest) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `INSERT INTO lock_tests (test_id, device_id, created_at, due_at)
		VALUES ($1, $2, $3, $4)`, t.TestID, t.DeviceID, t.CreatedAt, t.DueAt)
	return err
}

const lockTestColumns = `test_id, device_id, device_session_id, created_at, due_at,
	sent_at, received_at, notification_shown, status`

func scanLockTest(row pgx.Row) (*LockTest, error) {
	var t LockTest
	err := row.Scan(&t.TestID, &t.DeviceID, &t.DeviceSessionID, &t.CreatedAt, &t.DueAt,
		&t.SentAt, &t.ReceivedAt, &t.NotificationShown, &t.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &t, err
}

func (s *Store) LockTest(ctx context.Context, deviceID, testID string) (*LockTest, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	return scanLockTest(exec.QueryRow(ctx, `SELECT `+lockTestColumns+` FROM lock_tests
		WHERE device_id = $1 AND test_id = $2`, deviceID, testID))
}

func (s *Store) DueLockTests(ctx context.Context, at time.Time) ([]LockTest, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT `+lockTestColumns+` FROM lock_tests
		WHERE status = 'scheduled' AND due_at <= $1 ORDER BY due_at LIMIT 100`, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LockTest
	for rows.Next() {
		t, err := scanLockTest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// NextLockTestDue returns the earliest due time of a scheduled test, or nil when nothing is scheduled.
func (s *Store) NextLockTestDue(ctx context.Context) (*time.Time, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	var next *time.Time
	err = exec.QueryRow(ctx, `SELECT min(due_at) FROM lock_tests WHERE status = 'scheduled'`).Scan(&next)
	return next, err
}

// AttemptLockTest claims a single delivery attempt before enqueueing it. Only a receipt proves delivery.
// A zero session means that no capable connection was available at the scheduled time.
func (s *Store) AttemptLockTest(ctx context.Context, testID string, sessionID int64, at time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	result, err := exec.Exec(ctx, `UPDATE lock_tests SET
		status = CASE WHEN $2 = 0 THEN 'unavailable' ELSE 'sent' END,
		device_session_id = NULLIF($2, 0), sent_at = CASE WHEN $2 = 0 THEN NULL ELSE $3 END
		WHERE test_id = $1 AND status = 'scheduled' AND due_at <= $3
		AND ($2 = 0 OR EXISTS (SELECT 1 FROM device_sessions s
			WHERE s.id = $2 AND s.device_id = lock_tests.device_id AND s.disconnected_at IS NULL))`,
		testID, sessionID, at)
	return result.RowsAffected() == 1, err
}

// ReceiveLockTest preserves the first receipt so retries cannot rewrite the observed result.
func (s *Store) ReceiveLockTest(ctx context.Context, deviceID, testID string, shown *bool, at time.Time) (*LockTest, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	return scanLockTest(exec.QueryRow(ctx, `UPDATE lock_tests SET
		status = 'received', received_at = COALESCE(received_at, $4),
		notification_shown = CASE WHEN received_at IS NULL THEN $3 ELSE notification_shown END
		WHERE device_id = $1 AND test_id = $2 AND status IN ('sent', 'received')
		RETURNING `+lockTestColumns, deviceID, testID, shown, at))
}

// RecoverLockTests never delivers an overdue test after downtime as if it had arrived on time.
func (s *Store) RecoverLockTests(ctx context.Context, at time.Time) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE lock_tests SET status = 'interrupted'
		WHERE status = 'scheduled' AND due_at <= $1`, at)
	return err
}

func (s *Store) PruneLockTests(ctx context.Context, before time.Time) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `DELETE FROM lock_tests WHERE created_at < $1`, before)
	return err
}
