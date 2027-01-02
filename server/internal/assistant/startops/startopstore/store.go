// Package startopstore persists conversation-start deduplication receipts
// (assistant_start_ops) in PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package startopstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// AssistantStartOpState is the persisted lifecycle state of a conversation-start deduplication receipt
// (migrations/manager/20261208023734_assistant_start_ops.sql): one of the four values below, a closed set rather than a
// named string, so no other text passes for a state. The column is read with ParseAssistantStartOpState and written
// with String. The zero value is no state: Valid says false.
type AssistantStartOpState struct{ name string }

var (
	AssistantStartOpPending = AssistantStartOpState{"pending"}
	AssistantStartOpDone    = AssistantStartOpState{"done"}
	AssistantStartOpFailed  = AssistantStartOpState{"failed"}
	AssistantStartOpUnknown = AssistantStartOpState{"unknown"}
)

// ParseAssistantStartOpState is the state the state column holds; false for any other text.
func ParseAssistantStartOpState(raw string) (AssistantStartOpState, bool) {
	for _, s := range []AssistantStartOpState{AssistantStartOpPending, AssistantStartOpDone, AssistantStartOpFailed, AssistantStartOpUnknown} {
		if s.name == raw {
			return s, true
		}
	}
	return AssistantStartOpState{}, false
}

// String is the state as the state column holds it ("" for the zero value).
func (s AssistantStartOpState) String() string { return s.name }

// Valid reports whether s is one of the persisted assistant_start_ops states.
func (s AssistantStartOpState) Valid() bool { return s.name != "" }

// AssistantStartOp is one durable POST /api/v1/assistant/conversations receipt keyed by X-Persona-Op-Id.
// Exported as a type alias over an unexported struct so cross-package field access stays identical to the
// migrated internal/db shape while keeping app-exported-record at zero.
type AssistantStartOp = assistantStartOp

type assistantStartOp struct {
	OpID            proto.StartOpID
	Caller          string
	Digest          string
	TargetMachineID wireids.MachineID // Empty before dispatch and on receipts written by older managers.
	State           AssistantStartOpState
	Result          []byte
	CreatedAt       time.Time
	UpdatedAt       time.Time
	RecoveredAt     time.Time
}

// unfinishedAssistantStartOp matches a receipt its executor may still finalize: pending, or marked unknown by a next
// slot's RecoverAssistantStartOps while the previous slot was still finishing the start, with no result written yet.
const unfinishedAssistantStartOp = `(state = 'pending' OR (state = 'unknown' AND recovered_at IS NOT NULL AND result IS NULL))`

// recoverAssistantStartOpsSQL is RecoverAssistantStartOps's startup statement. It stays answerable from the
// assistant_start_ops_pending_idx partial index (TestPendingAssistantStartOpsIndexed verifies the query plan).
const recoverAssistantStartOpsSQL = `UPDATE assistant_start_ops SET state = 'unknown', recovered_at = now(), updated_at = now() WHERE state = 'pending'`

// Store owns PostgreSQL persistence for assistant_start_ops without expanding *db.DB.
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

// NewFromDB wraps database through db.NewExecutor so every statement uses the
// guarded pool, role bulkheads, and manager writer-lease fence.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// StartOpStoreHandle returns s so Store wrappers and embedded stores satisfy
// StoreOf without reflection.
func (s *Store) StartOpStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding *db.DB,
// adapts it to a *Store. Returns nil when raw cannot provide a start-op store.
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
	if p, ok := raw.(interface{ StartOpStoreHandle() *Store }); ok {
		return p.StartOpStoreHandle()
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

// embeddedDB recursively extracts a non-nil embedded *db.DB from a struct (or
// pointer to struct) wrapper that embeds *db.DB directly or through nested
// anonymous struct/interface fields without declaring StartOpStoreHandle /
// db.Executor. Pointer cycles are tracked via seen so self-referential wrappers
// terminate safely.
func embeddedDB(raw any) *db.DB {
	return embeddedDBValue(reflect.ValueOf(raw), make(map[uintptr]struct{}))
}

func embeddedDBValue(rv reflect.Value, seen map[uintptr]struct{}) *db.DB {
	if !rv.IsValid() {
		return nil
	}
	dbPtrType := reflect.TypeFor[*db.DB]()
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
		if d := embeddedDBValue(fv, seen); d != nil {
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

// BeginAssistantStartOp atomically claims op.OpID. Only the caller that receives claimed == true may execute the start;
// any other caller inspects the returned stored receipt.
func (s *Store) BeginAssistantStartOp(ctx context.Context, op AssistantStartOp) (*AssistantStartOp, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, false, err
	}
	tag, err := exec.Exec(ctx, `INSERT INTO assistant_start_ops (op_id, caller, digest)
		VALUES ($1, $2, $3) ON CONFLICT (op_id) DO NOTHING`,
		op.OpID.String(), op.Caller, op.Digest)
	if err != nil {
		return nil, false, err
	}
	stored, err := s.AssistantStartOp(ctx, op.OpID)
	return stored, tag.RowsAffected() == 1, err
}

// AssistantStartOp reads one receipt by its op_id; returns nil, nil when absent.
func (s *Store) AssistantStartOp(ctx context.Context, opID proto.StartOpID) (*AssistantStartOp, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	var op AssistantStartOp
	var rawID, rawState string
	var recoveredAt *time.Time
	err = exec.QueryRow(ctx, `SELECT op_id, caller, digest, COALESCE(target_machine_id, ''), state, result, created_at, updated_at,
		CASE WHEN state = 'unknown' AND result IS NULL THEN recovered_at END
		FROM assistant_start_ops WHERE op_id = $1`,
		opID.String()).Scan(&rawID, &op.Caller, &op.Digest, &op.TargetMachineID, &rawState,
		&op.Result, &op.CreatedAt, &op.UpdatedAt, &recoveredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	op.OpID = proto.StartOpID(rawID)
	state, ok := ParseAssistantStartOpState(rawState)
	if !ok {
		return nil, fmt.Errorf("assistant start op %s: unknown state %q", rawID, rawState)
	}
	op.State = state
	if recoveredAt != nil {
		op.RecoveredAt = recoveredAt.UTC()
	}
	return &op, nil
}

// BindAssistantStartTarget authorizes the first dispatch only while the original claim is pending.
// Recovery allows a late finish, but never a new dispatch on an unknown receipt.
func (s *Store) BindAssistantStartTarget(ctx context.Context, opID proto.StartOpID, machine wireids.MachineID) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE assistant_start_ops SET target_machine_id = $2, updated_at = now()
		WHERE op_id = $1 AND state = 'pending' AND target_machine_id IS NULL AND $2 <> ''`,
		opID.String(), machine.String())
	return tag.RowsAffected() == 1, err
}

// FinishAssistantStartOp records a terminal or unknown outcome once. Like FinishClientOp and FinishMCPCallOp, it writes
// over a pending receipt or one a next slot's startup marked unknown with recovered_at while the previous slot was
// still finishing the start. False means the caller must not assume it wrote the winning result.
func (s *Store) FinishAssistantStartOp(ctx context.Context, opID proto.StartOpID, state AssistantStartOpState, result []byte) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	var payload any
	if len(result) > 0 {
		payload = result
	}
	tag, err := exec.Exec(ctx, `UPDATE assistant_start_ops SET state = $2, result = $3, recovered_at = NULL, updated_at = now()
		WHERE op_id = $1 AND `+unfinishedAssistantStartOp,
		opID.String(), state.String(), payload)
	return tag.RowsAffected() == 1, err
}

// ForgetAssistantStartOp releases an unfinished receipt after a retryable pre-start failure so a retry with the same
// op_id can claim and run cleanly.
func (s *Store) ForgetAssistantStartOp(ctx context.Context, opID proto.StartOpID) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `DELETE FROM assistant_start_ops
		WHERE op_id = $1 AND `+unfinishedAssistantStartOp,
		opID.String())
	return err
}

// ReconcileAssistantStartOp upgrades an unknown receipt to done once the node confirms via start.status(op_id) that
// the original conversation started. It reports whether this caller won the conditional update.
func (s *Store) ReconcileAssistantStartOp(ctx context.Context, opID proto.StartOpID, machine wireids.MachineID, result []byte) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	var payload any
	if len(result) > 0 {
		payload = result
	}
	tag, err := exec.Exec(ctx, `UPDATE assistant_start_ops SET state = 'done', result = $2, recovered_at = NULL, updated_at = now()
		WHERE op_id = $1 AND state = 'unknown' AND target_machine_id = $3`,
		opID.String(), payload, machine.String())
	return tag.RowsAffected() == 1, err
}

// DeleteExpiredAssistantStartOp deletes one non-pending receipt created at or before cutoff so an expired op_id can be
// reclaimed without racing an active pending execution.
func (s *Store) DeleteExpiredAssistantStartOp(ctx context.Context, opID proto.StartOpID, before time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `DELETE FROM assistant_start_ops
		WHERE op_id = $1 AND state <> 'pending' AND created_at <= $2`,
		opID.String(), before.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RecoverAssistantStartOps marks pending receipts from a previous manager process as unknown with recovered_at = now(),
// so a previous slot still draining behind the hub edge can still write the final outcome while retries wait within grace.
func (s *Store) RecoverAssistantStartOps(ctx context.Context) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, recoverAssistantStartOpsSQL)
	return err
}

// CleanupAssistantStartOps removes expired non-pending receipts created at or before the retention cutoff.
func (s *Store) CleanupAssistantStartOps(ctx context.Context, before time.Time) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `DELETE FROM assistant_start_ops WHERE created_at <= $1 AND state <> 'pending'`, before.UTC())
	return err
}
