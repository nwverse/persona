// Package heldstore persists held offline messages and new-Agent start requests
// in PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package heldstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
)

// ---- held_operations (#10661, internal/devices held.go) ----

// HeldKindMessage is a held_operations row's kind for the owner's message to an existing Agent (a session.send).
const HeldKindMessage = "message"

// HeldKindStart is a held_operations row's kind for the owner's new-Agent start while its computer is away (#10674).
const HeldKindStart = "start"

// A HeldOperation's states.
const (
	HeldWaiting = "waiting" // sent by itself once its computer is back
	HeldSending = "sending" // being sent now; a manager that stopped meanwhile left it so (RecoverHeldOperations)
	HeldFailed  = "failed"  // given up: the owner retries or deletes it
)

// Why a HeldOperation failed.
const (
	HeldUnclear = "unclear" // a try whose outcome is unknown: it may have arrived
	HeldRefused = "refused" // the computer refused it, nothing typed (Error says why)
	HeldExpired = "expired" // its computer was away for a whole day
	// HeldUnconfirmed: one that may have arrived was looked for in its transcript and not found, or the transcript
	// could not be read: not proof it did not arrive (the node's tie of a line to its id does not always last), so it
	// waits for the owner; a Retry of it sends it as it is.
	HeldUnconfirmed = "unconfirmed"

	// HeldSignedOut means the device credential that sent the message was revoked.
	HeldSignedOut = "signed_out"
)

// HeldOperation is a row of held_operations: an operation the owner sent to a computer while it was away, held by its
// manager. Call is the devicewire.NodeCall as the hub sent it, caller and submission included (HeldOperations leaves it
// out: a held message's pictures are read only when it goes); Text and Images are what its row shows of it (its
// params' text, how many pictures). SentAt is when the owner sent it, HeldAt when it began to wait (a Retry starts it
// again), TriedAt when its latest try began (zero: never tried). A waiting one whose Failure is HeldUnclear was retried
// by the owner after a try that may have arrived: its session's transcript is looked at before it goes.
//
// Exported as a type alias over an unexported record so cross-package field access stays identical to the migrated
// internal/db shape while keeping this application package's app-exported-record count at zero.
type HeldOperation = heldOperation

type heldOperation struct {
	Seq          int64
	Kind         string
	OpID         string
	MachineID    string
	SessionID    string
	Call         json.RawMessage
	Lang         string
	State        string
	Failure      string
	Error        string
	SentAt       time.Time
	HeldAt       time.Time
	TriedAt      time.Time
	Attempts     int
	Text         string
	Images       int
	CredentialID string
	Meta         json.RawMessage
}

// Store owns PostgreSQL persistence for held_operations without expanding *db.DB.
type Store struct {
	exec db.Executor
}

// New builds a Store over any db.Executor implementation.
func New(exec db.Executor) *Store {
	if exec == nil {
		return &Store{}
	}
	if h, ok := exec.(*db.SQLHandle); ok {
		if h == nil {
			return &Store{}
		}
		return &Store{exec: *h}
	}
	if rv := reflect.ValueOf(exec); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return &Store{}
	}
	return &Store{exec: exec}
}

// NewFromDB wraps database through db.NewExecutor so every statement uses the
// guarded pool, role bulkheads, and manager writer-lease fence.
func NewFromDB(database *db.DB) *Store {
	if database == nil {
		return &Store{}
	}
	return New(db.NewExecutor(database))
}

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, *db.SQLHandle, or db.Executor, adapts it to a
// *Store. Returns nil when raw cannot provide a held-operations store.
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
	if p, ok := raw.(interface{ HeldStoreHandle() *Store }); ok {
		return p.HeldStoreHandle()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		if rv := reflect.ValueOf(exec); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil
		}
		return New(exec)
	}
	if embedded := embeddedDB(raw); embedded != nil {
		return NewFromDB(embedded)
	}
	return nil
}

// embeddedDB extracts a non-nil embedded *db.DB from a struct (or pointer to struct)
// wrapper that embeds *db.DB without declaring its own HeldStoreHandle / db.Executor.
func embeddedDB(raw any) *db.DB {
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() {
		return nil
	}
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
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
		if !f.Anonymous || f.Type != dbPtrType {
			continue
		}
		fv := rv.Field(i)
		if !fv.IsNil() && fv.CanInterface() {
			if d, ok := fv.Interface().(*db.DB); ok && d != nil {
				return d
			}
		}
	}
	return nil
}

// Resolve returns raw as a T when raw already implements T, else adapts raw via
// StoreOf and asserts T on the resulting *Store. It returns the zero value of T
// when raw is nil, a typed-nil pointer, or cannot satisfy T.
func Resolve[T any](raw any) T {
	var zero T
	if raw == nil {
		return zero
	}
	if rv := reflect.ValueOf(raw); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return zero
	}
	if direct, ok := raw.(T); ok {
		return direct
	}
	if s := StoreOf(raw); s != nil {
		if v, ok := any(s).(T); ok {
			return v
		}
	}
	return zero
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
	if rv := reflect.ValueOf(s.exec); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return nil, db.ErrNilExecutor
	}
	return s.exec, nil
}

// heldShown is what a row shows of its call, read in the database (a held message's or start's pictures never leave it for that).
const heldShown = `coalesce(call->'params'->>'text', call->'params'->>'prompt', ''),
	CASE WHEN jsonb_typeof(call->'params'->'images') = 'array' THEN jsonb_array_length(call->'params'->'images') ELSE 0 END,
	coalesce(nullif(call->'caller'->>'credential_id', ''), call->'principal'->>'id', ''),
	call->'meta'`

const heldColumns = `seq, kind, op_id, machine_id, session_id, call, lang, state, failure, error, sent_at, held_at, tried_at, attempts, ` + heldShown

func scanHeld(row pgx.Row) (HeldOperation, error) {
	var o HeldOperation
	var tried *time.Time
	err := row.Scan(&o.Seq, &o.Kind, &o.OpID, &o.MachineID, &o.SessionID, &o.Call, &o.Lang, &o.State, &o.Failure, &o.Error,
		&o.SentAt, &o.HeldAt, &tried, &o.Attempts, &o.Text, &o.Images, &o.CredentialID, &o.Meta)
	if tried != nil {
		o.TriedAt = *tried
	}
	return o, err
}

// HoldOperation keeps op, waiting. The same operation held already (kind, machine, session and op id) is not held
// again: that row comes back, with fresh false. A zero SentAt is now, a zero HeldAt its SentAt.
func (s *Store) HoldOperation(ctx context.Context, op HeldOperation) (HeldOperation, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return HeldOperation{}, false, err
	}
	if op.SentAt.IsZero() {
		op.SentAt = time.Now()
	}
	if op.HeldAt.IsZero() {
		op.HeldAt = op.SentAt
	}
	held, err := scanHeld(exec.QueryRow(ctx, `INSERT INTO held_operations
		(kind, op_id, machine_id, session_id, call, lang, sent_at, held_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (kind, machine_id, session_id, op_id) DO NOTHING RETURNING `+heldColumns,
		op.Kind, op.OpID, op.MachineID, op.SessionID, string(op.Call), op.Lang, op.SentAt.UTC(), op.HeldAt.UTC()))
	if err == nil {
		return held, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return HeldOperation{}, false, err
	}
	held, found, err := s.HeldOperationOf(ctx, op.Kind, op.MachineID, op.SessionID, op.OpID)
	if err == nil && !found {
		err = pgx.ErrNoRows // dropped between the two statements
	}
	return held, false, err
}

// HeldOperationOf is the held operation of kind for machine, session and op id; false when there is none.
func (s *Store) HeldOperationOf(ctx context.Context, kind, machine, session, opID string) (HeldOperation, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return HeldOperation{}, false, err
	}
	held, err := scanHeld(exec.QueryRow(ctx, `SELECT `+heldColumns+` FROM held_operations
		WHERE kind = $1 AND machine_id = $2 AND session_id = $3 AND op_id = $4`, kind, machine, session, opID))
	if errors.Is(err, pgx.ErrNoRows) {
		return HeldOperation{}, false, nil
	}
	return held, err == nil, err
}

// HeldOperations are every held operation of kind, in the order they were held, without their Call (Text and Images
// say what their rows show).
func (s *Store) HeldOperations(ctx context.Context, kind string) ([]HeldOperation, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT seq, kind, op_id, machine_id, session_id, NULL::jsonb, lang, state, failure,
		error, sent_at, held_at, tried_at, attempts, `+heldShown+` FROM held_operations WHERE kind = $1 ORDER BY seq`, kind)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (HeldOperation, error) { return scanHeld(r) })
}

// RecoverHeldOperations fails, as unclear, every operation of kind a manager left being sent: it stopped during the
// try, so whether it arrived is not known, and it is never sent again by itself. It says how many there were.
func (s *Store) RecoverHeldOperations(ctx context.Context, kind string) (int64, error) {
	exec, err := s.executor()
	if err != nil {
		return 0, err
	}
	tag, err := exec.Exec(ctx, `UPDATE held_operations SET state = 'failed', failure = 'unclear', error = ''
		WHERE kind = $1 AND state = 'sending'`, kind)
	return tag.RowsAffected(), err
}

// ClaimHeldOperation marks waiting operation seq as being sent from at, before its try, and gives back the row as it
// is now (its Call to send, the attempts that name this try): false when it is not waiting (gone, or taken already),
// and then it must not be sent.
func (s *Store) ClaimHeldOperation(ctx context.Context, seq int64, at time.Time) (HeldOperation, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return HeldOperation{}, false, err
	}
	held, err := scanHeld(exec.QueryRow(ctx, `UPDATE held_operations SET state = 'sending', tried_at = $2,
		attempts = attempts + 1 WHERE seq = $1 AND state = 'waiting' RETURNING `+heldColumns, seq, at.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return HeldOperation{}, false, nil
	}
	return held, err == nil, err
}

// SettleHeldOperation moves operation seq from state from to state (with why it failed and the computer's words):
// false when it was not in from.
func (s *Store) SettleHeldOperation(ctx context.Context, seq int64, from, state, failure, reason string) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE held_operations SET state = $3, failure = $4, error = $5
		WHERE seq = $1 AND state = $2`, seq, from, state, failure, reason)
	return tag.RowsAffected() == 1, err
}

// SettleHeldTry moves operation seq from being sent to state, only while the try it was judged on (its attempts then)
// is still its latest: a repair, or the owner's change over a try that is over, never overwrites a newer claim (this
// manager's after a Retry, or another's in a switch-over). False when it is not that try being sent.
func (s *Store) SettleHeldTry(ctx context.Context, seq int64, attempts int, state, failure, reason string) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE held_operations SET state = $3, failure = $4, error = $5
		WHERE seq = $1 AND state = 'sending' AND attempts = $2`, seq, attempts, state, failure, reason)
	return tag.RowsAffected() == 1, err
}

// DeleteHeldTry drops operation seq while that try (its attempts then) is the one being sent. False otherwise.
func (s *Store) DeleteHeldTry(ctx context.Context, seq int64, attempts int) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `DELETE FROM held_operations WHERE seq = $1 AND state = 'sending' AND attempts = $2`, seq, attempts)
	return tag.RowsAffected() == 1, err
}

// RetryHeldOperation is the owner's Retry on failed operation seq: waiting again, a new wait from at. One whose try
// may have arrived (HeldUnclear) keeps that mark while it waits (check true): its transcript is looked at before it
// goes, so it is never sent twice. ok false when it is not failed (gone, waiting, or being sent: another manager on
// the same database in a switch-over may be sending it, and it must not be made to wait again and go twice).
func (s *Store) RetryHeldOperation(ctx context.Context, seq int64, at time.Time) (ok, check bool, err error) {
	exec, err := s.executor()
	if err != nil {
		return false, false, err
	}
	var failure string
	err = exec.QueryRow(ctx, `UPDATE held_operations SET state = 'waiting', error = '', held_at = $2,
		failure = CASE WHEN failure = 'unclear' THEN 'unclear' ELSE '' END
		WHERE seq = $1 AND state = 'failed' AND failure <> 'signed_out' RETURNING failure`, seq, at.UTC()).Scan(&failure)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, failure == HeldUnclear, err
}

// DeleteUnsureHeld drops an operation of kind for machine, session and op id whose hold the manager could not confirm
// (the insert's answer and the look-up after it both failed): only while it waits untried, so a hold confirmed since
// (a retry of the same id) or a try begun is never touched. False when there is no such row.
func (s *Store) DeleteUnsureHeld(ctx context.Context, kind, machine, session, opID string) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `DELETE FROM held_operations WHERE kind = $1 AND machine_id = $2 AND session_id = $3
		AND op_id = $4 AND state = 'waiting' AND attempts = 0`, kind, machine, session, opID)
	return tag.RowsAffected() == 1, err
}

// RenewHeldOperation starts waiting operation seq's wait again from at: one held behind a message that may have
// arrived waits for the owner, not for its computer. False when it is not waiting.
func (s *Store) RenewHeldOperation(ctx context.Context, seq int64, at time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE held_operations SET held_at = $2 WHERE seq = $1 AND state = 'waiting'`, seq, at.UTC())
	return tag.RowsAffected() == 1, err
}

// DeleteHeldOperation drops operation seq, only while in one of states when any are given, else only while it is not
// being sent (the owner's Delete: another manager on the same database in a switch-over may be sending it). False when
// no such row was there.
func (s *Store) DeleteHeldOperation(ctx context.Context, seq int64, states ...string) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	var tag pgconn.CommandTag
	if len(states) == 0 {
		tag, err = exec.Exec(ctx, `DELETE FROM held_operations WHERE seq = $1 AND state <> 'sending'`, seq)
	} else {
		tag, err = exec.Exec(ctx, `DELETE FROM held_operations WHERE seq = $1 AND state = ANY($2)`, seq, states)
	}
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
