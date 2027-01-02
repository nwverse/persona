// Package phonewritestore persists durable delivery receipts for confirmed phone
// writes in PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package phonewritestore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	PhoneWritePendingLimit = 100
	PhoneWriteHistoryLimit = 1000
	PhoneWriteArgsLimit    = 64 << 10
	PhoneWriteResultLimit  = 64 << 10
	PhoneWriteRetention    = 30 * 24 * time.Hour
)

var ErrPhoneWriteQueueFull = errors.New("phone write queue is full (100 pending writes)")

// PhoneWrite is a durable delivery receipt, not proof that a phone has performed the write.
// Exported as a type alias over an unexported record so JSON tags and cross-package field
// access stay identical to the migrated internal/db shape while keeping app-exported-record
// at zero.
type PhoneWrite = phoneWrite

type phoneWrite struct {
	ID        string          `json:"id"`
	Tool      string          `json:"tool"`
	Args      json.RawMessage `json:"args"`
	State     string          `json:"state"`
	Result    json.RawMessage `json:"result,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

const phoneWriteColumns = `id, tool, args, state, result, created_at, updated_at`

const findQueuedPhoneWriteSQL = `SELECT ` + phoneWriteColumns + ` FROM phone_write_queue
	WHERE state = 'queued' AND tool = $1 AND args = $2::jsonb ORDER BY sequence LIMIT 1`

const queuedPhoneWritesSQL = `SELECT ` + phoneWriteColumns + ` FROM phone_write_queue
	WHERE state = 'queued' ORDER BY sequence LIMIT $1`

// Store owns PostgreSQL persistence for phone_write_queue without expanding *db.DB.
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

// NewFromDB wraps database through db.NewExecutor so every statement and
// transaction uses the guarded pool, role bulkheads, and manager writer-lease
// fence.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// PhoneWriteStoreHandle returns s so Store wrappers and embedded stores satisfy
// StoreOf without reflection.
func (s *Store) PhoneWriteStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding *db.DB,
// adapts it to a *Store. Returns nil when raw cannot provide a phone-write store.
func StoreOf(raw any) *Store {
	if raw == nil || isTypedNil(raw) {
		return nil
	}
	switch v := raw.(type) {
	case *Store:
		return v
	case *db.DB:
		return NewFromDB(v)
	case db.SQLHandle:
		return New(v)
	case *db.SQLHandle:
		return New(v)
	}
	if p, ok := raw.(interface{ PhoneWriteStoreHandle() *Store }); ok {
		return p.PhoneWriteStoreHandle()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		return New(exec)
	}
	if embedded := embeddedDB(raw); embedded != nil {
		return NewFromDB(embedded)
	}
	return nil
}

// Resolve returns raw as a T when raw already implements T (rejecting nil and
// typed-nil values), else adapts raw via StoreOf and asserts T on the resulting
// *Store. It preserves custom test fakes and wrappers while seamlessly adapting
// raw *db.DB / db.SQLHandle / embedded-*db.DB stores.
func Resolve[T any](raw any) (T, bool) {
	var zero T
	if raw == nil || isTypedNil(raw) {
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

func isTypedNil(raw any) bool {
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() {
		return true
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}

// embeddedDB recursively extracts a non-nil embedded *db.DB from a struct (or
// pointer to struct) wrapper that embeds *db.DB directly or through nested
// anonymous struct/interface fields without declaring PhoneWriteStoreHandle /
// db.Executor.
func embeddedDB(raw any) *db.DB {
	return embeddedDBValue(reflect.ValueOf(raw), map[uintptr]bool{})
}

func embeddedDBValue(rv reflect.Value, seen map[uintptr]bool) *db.DB {
	if !rv.IsValid() {
		return nil
	}
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		if rv.Kind() == reflect.Pointer {
			ptr := rv.Pointer()
			if seen[ptr] {
				return nil
			}
			seen[ptr] = true
			if rv.Type() == reflect.TypeFor[*db.DB]() && rv.CanInterface() {
				if d, ok := rv.Interface().(*db.DB); ok && d != nil {
					return d
				}
			}
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}
	rt := rv.Type()
	dbPtrType := reflect.TypeFor[*db.DB]()
	for i := range rt.NumField() {
		f := rt.Field(i)
		if !f.Anonymous {
			continue
		}
		fv := rv.Field(i)
		if f.Type == dbPtrType {
			if !fv.IsNil() && fv.CanInterface() {
				if d, ok := fv.Interface().(*db.DB); ok && d != nil {
					return d
				}
			}
			continue
		}
		if d := embeddedDBValue(fv, seen); d != nil {
			return d
		}
	}
	return nil
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	if h, ok := s.exec.(*db.SQLHandle); ok {
		if h == nil {
			return nil, db.ErrNilExecutor
		}
		if !h.Attached() {
			return nil, db.ErrNilExecutor
		}
		return *h, nil
	}
	if h, ok := s.exec.(db.SQLHandle); ok {
		if !h.Attached() {
			return nil, db.ErrNilExecutor
		}
		return h, nil
	}
	if isTypedNil(s.exec) {
		return nil, db.ErrNilExecutor
	}
	return s.exec, nil
}

func scanPhoneWrite(row pgx.Row) (*PhoneWrite, error) {
	var write PhoneWrite
	err := row.Scan(&write.ID, &write.Tool, &write.Args, &write.State, &write.Result, &write.CreatedAt, &write.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &write, nil
}

// The transaction lock makes admission, deduplication and pruning atomic across hub database pools.
func (s *Store) phoneWriteTransaction(ctx context.Context, f func(context.Context, pgx.Tx) error) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	return exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('phone_write_queue', 0))`); err != nil {
			return err
		}
		return f(ctx, tx)
	})
}

func prunePhoneWrites(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `DELETE FROM phone_write_queue WHERE state NOT IN ('queued', 'delivering') AND
		(updated_at < now() - $1 * interval '1 second' OR sequence IN (
			SELECT sequence FROM phone_write_queue WHERE state NOT IN ('queued', 'delivering')
			ORDER BY updated_at DESC, sequence DESC OFFSET $2))`, int64(PhoneWriteRetention/time.Second), PhoneWriteHistoryLimit)
	return err
}

func validatePhoneWriteArgs(args json.RawMessage) error {
	var object map[string]json.RawMessage
	if len(args) > PhoneWriteArgsLimit || json.Unmarshal(args, &object) != nil || object == nil {
		return errors.New("phone write arguments must be a JSON object of at most 64 KiB")
	}
	return nil
}

// FindQueuedPhoneWrite prevents an opt-in retry from bypassing a queued receipt when the phone reconnects.
func (s *Store) FindQueuedPhoneWrite(ctx context.Context, tool string, args json.RawMessage) (*PhoneWrite, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if err := validatePhoneWriteArgs(args); err != nil {
		return nil, err
	}
	return scanPhoneWrite(exec.QueryRow(ctx, findQueuedPhoneWriteSQL, tool, args))
}

// EnqueuePhoneWrite returns an existing queued receipt for equal JSON, ignoring object key order and numeric spelling.
func (s *Store) EnqueuePhoneWrite(ctx context.Context, id, tool string, args json.RawMessage) (*PhoneWrite, error) {
	if _, err := s.executor(); err != nil {
		return nil, err
	}
	if err := validatePhoneWriteArgs(args); err != nil {
		return nil, err
	}
	if id == "" || tool == "" || len(id) > 128 || len(tool) > 256 {
		return nil, errors.New("invalid phone write ID or tool name")
	}
	var write *PhoneWrite
	err := s.phoneWriteTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := prunePhoneWrites(ctx, tx); err != nil {
			return err
		}
		var err error
		write, err = scanPhoneWrite(tx.QueryRow(ctx, findQueuedPhoneWriteSQL, tool, args))
		if err != nil || write != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM phone_write_queue WHERE state IN ('queued', 'delivering')`).Scan(&count); err != nil {
			return err
		}
		if count >= PhoneWritePendingLimit {
			return ErrPhoneWriteQueueFull
		}
		write, err = scanPhoneWrite(tx.QueryRow(ctx, `INSERT INTO phone_write_queue (id, tool, args)
			VALUES ($1, $2, $3) RETURNING `+phoneWriteColumns, id, tool, args))
		return err
	})
	return write, err
}

// PhoneWrites lists receipts without changing them. Admission and completion prune terminal history.
func (s *Store) PhoneWrites(ctx context.Context) ([]PhoneWrite, error) {
	return s.phoneWriteRows(ctx, `SELECT `+phoneWriteColumns+` FROM phone_write_queue ORDER BY sequence`)
}

// QueuedPhoneWrites reads only unsent writes through the pending index; idle delivery polls never read history.
func (s *Store) QueuedPhoneWrites(ctx context.Context) ([]PhoneWrite, error) {
	return s.phoneWriteRows(ctx, queuedPhoneWritesSQL, PhoneWritePendingLimit)
}

func (s *Store) phoneWriteRows(ctx context.Context, query string, args ...any) ([]PhoneWrite, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	writes := []PhoneWrite{}
	for rows.Next() {
		write, err := scanPhoneWrite(rows)
		if err != nil {
			return nil, err
		}
		writes = append(writes, *write)
	}
	return writes, rows.Err()
}

// ClaimPhoneWrite records the delivery attempt before any bytes can be sent to the phone.
func (s *Store) ClaimPhoneWrite(ctx context.Context, id string) (bool, error) {
	claimed := false
	err := s.phoneWriteTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE phone_write_queue SET state = 'delivering', updated_at = now()
			WHERE id = $1 AND state = 'queued'`, id)
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed, err
}

// FinishPhoneWrite cannot change a terminal receipt, including one recovered as uncertain after a restart.
func (s *Store) FinishPhoneWrite(ctx context.Context, id, state string, result json.RawMessage) error {
	if _, err := s.executor(); err != nil {
		return err
	}
	if len(result) > PhoneWriteResultLimit {
		return errors.New("phone write result exceeds 64 KiB")
	}
	switch state {
	case "succeeded", "declined", "uncertain", "failed":
	default:
		return errors.New("invalid phone write result state")
	}
	return s.phoneWriteTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE phone_write_queue SET state = $2, result = $3, updated_at = now()
			WHERE id = $1 AND state = 'delivering'`, id, state, result); err != nil {
			return err
		}
		return prunePhoneWrites(ctx, tx)
	})
}

// CancelPhoneWrite returns the current receipt; only a queued write can become cancelled.
func (s *Store) CancelPhoneWrite(ctx context.Context, id string) (*PhoneWrite, error) {
	var write *PhoneWrite
	err := s.phoneWriteTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE phone_write_queue SET state = 'cancelled', updated_at = now()
			WHERE id = $1 AND state = 'queued'`, id); err != nil {
			return err
		}
		var err error
		write, err = scanPhoneWrite(tx.QueryRow(ctx, `SELECT `+phoneWriteColumns+` FROM phone_write_queue WHERE id = $1`, id))
		return err
	})
	return write, err
}

// RecoverPhoneWrites never retries an attempt whose phone may have completed the write before the hub stopped.
func (s *Store) RecoverPhoneWrites(ctx context.Context) error {
	return s.phoneWriteTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE phone_write_queue SET state = 'uncertain', updated_at = now()
			WHERE state = 'delivering'`)
		return err
	})
}
