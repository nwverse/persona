// Package projectreviewstore persists project-review episode observations and
// delivery queue state in PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package projectreviewstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// ProjectReviewDelivery is one queued project-review delivery row.
// Exported as a type alias over an unexported struct so cross-package field
// access stays identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type ProjectReviewDelivery = projectReviewDelivery

// Delivery is a concise alias for ProjectReviewDelivery.
type Delivery = projectReviewDelivery

type projectReviewDelivery struct {
	ID           string
	Event        json.RawMessage
	RetryAt      time.Time
	Attempts     int
	HistoryAfter *int
	ReviewOnly   bool
	// Downgraded: reserved with a scoped prompt, later resent as triage. The scoped text may have landed first.
	Downgraded bool
	// Sends: native sends started, each under its own client message ID. SendConfirmed: the hub took the latest,
	// at SendConfirmedAt.
	Sends           int
	SendConfirmed   bool
	SendConfirmedAt time.Time
}

// Store owns PostgreSQL persistence for project_review_state and
// project_review_deliveries without expanding *db.DB.
type Store struct {
	exec db.Executor
}

// New builds a Store over any db.Executor implementation.
func New(exec db.Executor) *Store {
	if exec == nil || isTypedNil(exec) {
		return &Store{}
	}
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

// ProjectReviewStoreHandle returns s so Store wrappers and embedded stores
// satisfy StoreOf without reflection.
func (s *Store) ProjectReviewStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding
// *db.DB, adapts it to a *Store. Returns nil when raw cannot provide a
// project-review store.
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
	if p, ok := raw.(interface{ ProjectReviewStoreHandle() *Store }); ok {
		return p.ProjectReviewStoreHandle()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil && !isTypedNil(exec) {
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

// embeddedDB extracts a non-nil embedded *db.DB from a struct (or pointer to
// struct) wrapper that embeds *db.DB without declaring its own
// ProjectReviewStoreHandle / db.Executor. Pointer cycles are tracked via seen.
func embeddedDB(raw any) *db.DB {
	return embeddedDBWalk(reflect.ValueOf(raw), make(map[uintptr]struct{}))
}

var dbPtrType = reflect.TypeFor[*db.DB]()

func embeddedDBWalk(rv reflect.Value, seen map[uintptr]struct{}) *db.DB {
	if !rv.IsValid() {
		return nil
	}
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		if rv.Kind() == reflect.Pointer {
			ptr := rv.Pointer()
			if _, ok := seen[ptr]; ok {
				return nil
			}
			seen[ptr] = struct{}{}
			if rv.Type() == dbPtrType && rv.CanInterface() {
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
		if d := embeddedDBWalk(fv, seen); d != nil {
			return d
		}
	}
	return nil
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil || isTypedNil(s.exec) {
		return nil, db.ErrNilExecutor
	}
	if h, ok := s.exec.(*db.SQLHandle); ok {
		if h == nil || !h.Attached() {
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
	return s.exec, nil
}

// RecordProjectReview commits an observation and its delivery together. Replayed or older
// observations cannot open another episode after recovery. An owner input does not affect it.
func (s *Store) RecordProjectReview(ctx context.Context, id, target, binding string, event json.RawMessage, phase string, at time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	queued := false
	err = exec.Transaction(ctx, func(tx pgx.Tx) error {
		if phase != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO project_review_state VALUES ($1, '-infinity', '')
				ON CONFLICT DO NOTHING`, binding); err != nil {
				return err
			}
			var blocked string
			var older, same bool
			if err := tx.QueryRow(ctx, `SELECT block_reason, $2 < observed_at, $2 = observed_at
				FROM project_review_state WHERE binding=$1 FOR UPDATE`, binding, at).Scan(&blocked, &older, &same); err != nil {
				return err
			}
			switch phase {
			case "blocked":
				if older || same && blocked != "" {
					return nil
				}
				if blocked != "" {
					_, err := tx.Exec(ctx, `UPDATE project_review_state SET observed_at=$2 WHERE binding=$1`, binding, at)
					return err
				}
			case "working", "working_after_reconnect":
				// Postgres compares at as it stores it (microseconds), so a replayed row is the same, not newer.
				// A newer row is work, also when it is the first after a reconnect and the episode is a stall:
				// the stall is keyed by the same progress time.
				if older || same {
					return nil
				}
				phase = "working"
			}
			if phase != "working" {
				tag, err := tx.Exec(ctx, `INSERT INTO project_review_deliveries(id,target,event) VALUES ($1,$2,$3)
					ON CONFLICT (id) DO NOTHING`, id, target, event)
				if err != nil {
					return err
				}
				queued = tag.RowsAffected() > 0
				if !queued || older || same && blocked != "" {
					return nil
				}
			}
			_, err := tx.Exec(ctx, `UPDATE project_review_state SET observed_at=$2,
				block_reason=CASE WHEN $3='blocked' THEN $4::jsonb->>'kind' ELSE '' END WHERE binding=$1`,
				binding, at, phase, event)
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO project_review_deliveries(id,target,event) VALUES ($1,$2,$3)
			ON CONFLICT (id) DO NOTHING`, id, target, event)
		if err == nil {
			queued = tag.RowsAffected() > 0
		}
		return err
	})
	return queued, err
}

// NextProjectReview returns the head, even if it is waiting for its next attempt.
func (s *Store) NextProjectReview(ctx context.Context, target string) (ProjectReviewDelivery, bool, error) {
	var e ProjectReviewDelivery
	exec, err := s.executor()
	if err != nil {
		return e, false, err
	}
	var confirmedAt *time.Time
	err = exec.QueryRow(ctx, `SELECT id,event,retry_at,attempts,history_after,coalesce(review_only,false),scope_downgraded,sends,send_confirmed,
		send_confirmed_at FROM project_review_deliveries WHERE target=$1 AND settled_at IS NULL ORDER BY seq LIMIT 1`, target).Scan(&e.ID,
		&e.Event, &e.RetryAt, &e.Attempts, &e.HistoryAfter, &e.ReviewOnly, &e.Downgraded, &e.Sends, &e.SendConfirmed, &confirmedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, false, nil
	}
	if confirmedAt != nil {
		e.SendConfirmedAt = *confirmedAt
	}
	return e, err == nil, err
}

// RetryProjectReview advances attempts and sets the next retry timestamp and outcome for an unsettled delivery.
func (s *Store) RetryProjectReview(ctx context.Context, id string, retryAt time.Time, outcome string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE project_review_deliveries SET attempts=attempts+1,retry_at=$2,outcome=$3
		WHERE id=$1 AND settled_at IS NULL`, id, retryAt, outcome)
	return err
}

// SettleProjectReview marks an unsettled delivery as settled with the given outcome.
func (s *Store) SettleProjectReview(ctx context.Context, id, outcome string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE project_review_deliveries SET settled_at=now(),outcome=$2
		WHERE id=$1 AND settled_at IS NULL`, id, outcome)
	return err
}

// ReserveProjectReviewHistory saves the transcript position and scope before any native send.
func (s *Store) ReserveProjectReviewHistory(ctx context.Context, id string, after int, reviewOnly bool) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE project_review_deliveries
		SET history_after=$2,review_only=$3 WHERE id=$1 AND history_after IS NULL AND settled_at IS NULL`, id, after, reviewOnly)
	return err
}

// DowngradeProjectReview records that a reserved scoped delivery is now sent as triage only. It never upgrades.
func (s *Store) DowngradeProjectReview(ctx context.Context, id string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE project_review_deliveries SET review_only=true,scope_downgraded=true
		WHERE id=$1 AND history_after IS NOT NULL AND review_only IS NOT TRUE AND settled_at IS NULL`, id)
	return err
}

// BeginProjectReviewSend counts a native send before it starts and returns its number, which names its client
// message ID. The hub has not confirmed it yet.
func (s *Store) BeginProjectReviewSend(ctx context.Context, id string) (int, error) {
	exec, err := s.executor()
	if err != nil {
		return 0, err
	}
	var n int
	err = exec.QueryRow(ctx, `UPDATE project_review_deliveries SET sends=sends+1,send_confirmed=false,send_confirmed_at=NULL
		WHERE id=$1 AND settled_at IS NULL RETURNING sends`, id).Scan(&n)
	return n, err
}

// ConfirmProjectReviewSend records that the hub took send n at at, unless another send started since.
func (s *Store) ConfirmProjectReviewSend(ctx context.Context, id string, n int, at time.Time) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE project_review_deliveries SET send_confirmed=true,send_confirmed_at=$3
		WHERE id=$1 AND sends=$2 AND settled_at IS NULL`, id, n, at)
	return err
}

// AdvanceProjectReviewHistory moves the transcript position past a review turn that closed without a receipt, so
// the next send's echo and receipt are looked for after it.
func (s *Store) AdvanceProjectReviewHistory(ctx context.Context, id string, after int) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE project_review_deliveries SET history_after=$2,send_confirmed=false,send_confirmed_at=NULL
		WHERE id=$1 AND history_after IS NOT NULL AND history_after < $2 AND settled_at IS NULL`, id, after)
	return err
}
