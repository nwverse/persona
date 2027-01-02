// Package clientopstore persists durable client operation idempotency receipts
// in PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package clientopstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// ClientOp is a durable idempotency receipt for a client-initiated write.
// Exported as a type alias over an unexported record so JSON tags and cross-package
// field access stay identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type ClientOp = clientOp

type clientOp struct {
	ID        string          `json:"id"`
	DeviceID  string          `json:"device_id"`
	Kind      string          `json:"kind"`
	Target    json.RawMessage `json:"target"`
	Digest    string          `json:"digest"`
	State     string          `json:"state"`
	Result    json.RawMessage `json:"result"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	// RecoveredAt: when a hub's start made it unknown (RecoverClientOps) before its executor wrote an outcome, which
	// that executor may still do (FinishClientOp); nil otherwise. Not part of the receipt the apps read.
	RecoveredAt *time.Time `json:"-"`
}

// SettledOp is a receipt SettleClientOps settled: its op id, and the to-do its write named.
// Exported as a type alias over an unexported record to keep app-exported-record at zero.
type SettledOp = settledOp

type settledOp struct {
	ID, Todo string
}

// ErrClientOpFenceMismatch is returned by fenced client_ops completion when another executor has already taken over
// the pending receipt (advancing its updated_at fencing token).
var ErrClientOpFenceMismatch = errors.New("client operation ownership superseded")

const beginClientOpSQL = `WITH ins AS (
	INSERT INTO client_ops (id, device_id, kind, target, digest)
	VALUES ($1, $2, $3, $4, $5)
	ON CONFLICT (id) DO NOTHING
	RETURNING id::text, device_id, kind, target, digest, state, result, created_at, updated_at,
		CASE WHEN state = 'unknown' AND result IS NULL THEN recovered_at END AS recovered_at,
		true AS claimed
)
SELECT id, device_id, kind, target, digest, state, result, created_at, updated_at, recovered_at, claimed FROM ins
UNION ALL
SELECT id::text, device_id, kind, target, digest, state, result, created_at, updated_at,
	CASE WHEN state = 'unknown' AND result IS NULL THEN recovered_at END,
	false AS claimed
FROM client_ops
WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM ins)`

// unfinishedClientOp is the condition of a receipt its executor may still finish: pending, or made unknown by a
// hub's start (RecoverClientOps) while the executor ran on in the slot being switched away from, with no result yet.
const unfinishedClientOp = `(state = 'pending' OR (state = 'unknown' AND recovered_at IS NOT NULL AND result IS NULL))`

// RecoverClientOpsSQL is the startup statement of RecoverClientOps. It must stay answerable from the
// client_ops_pending partial index (migration 0417); TestPendingClientOpsIndexed checks the plan of this exact
// constant. recovered_at says the start, not the executor, made it unknown (migration 20261204190822).
const RecoverClientOpsSQL = `UPDATE client_ops SET state = 'unknown', recovered_at = now(), updated_at = now() WHERE state = 'pending'`

// Store owns PostgreSQL persistence for client_ops without expanding *db.DB.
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
// guarded pool, role bulkheads (including db.Send), and manager writer-lease fence.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// ClientOpStoreHandle returns s so Store wrappers and embedded stores satisfy
// StoreOf without reflection.
func (s *Store) ClientOpStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding *db.DB,
// adapts it to a *Store. Returns nil when raw cannot provide a client-op store.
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
	if p, ok := raw.(interface{ ClientOpStoreHandle() *Store }); ok {
		return p.ClientOpStoreHandle()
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
// anonymous struct/interface fields without declaring ClientOpStoreHandle /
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
	if isTypedNil(s.exec) {
		return nil, db.ErrNilExecutor
	}
	return s.exec, nil
}

// BeginClientOp atomically claims an ID and returns the stored row in one SQL statement.
// Only the successful inserter may execute it; a failed or timed-out call never leaves an orphan pending row.
func (s *Store) BeginClientOp(ctx context.Context, op ClientOp) (*ClientOp, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, false, err
	}
	// Under READ COMMITTED, a concurrent inserter that commits after our statement snapshot started causes
	// INSERT ON CONFLICT DO NOTHING to insert 0 rows while the UNION ALL SELECT cannot yet see the committed row,
	// returning pgx.ErrNoRows without inserting anything. Retry boundedly so a fresh snapshot reads or claims it.
	for range 4 {
		var stored ClientOp
		var claimed bool
		err := exec.QueryRow(ctx, beginClientOpSQL, op.ID, op.DeviceID, op.Kind, op.Target, op.Digest).Scan(
			&stored.ID, &stored.DeviceID, &stored.Kind, &stored.Target, &stored.Digest,
			&stored.State, &stored.Result, &stored.CreatedAt, &stored.UpdatedAt, &stored.RecoveredAt, &claimed,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		return &stored, claimed, nil
	}
	return nil, false, pgx.ErrNoRows
}

// ClaimOrphanClientOp atomically takes over an orphaned pending message receipt whose updated_at still matches
// expectedUpdatedAt, has remained quiet on the PostgreSQL server clock for at least staleAfter (protecting active
// peers during blue-green overlap without host clock skew), and for which sent_messages holds no record. On success
// it returns the new server-assigned updated_at as the fencing token for FinishClientOpFenced/ForgetClientOpFenced.
func (s *Store) ClaimOrphanClientOp(ctx context.Context, id string, expectedUpdatedAt time.Time, staleAfter time.Duration) (time.Time, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return time.Time{}, false, err
	}
	var nextUpdatedAt time.Time
	err = exec.QueryRow(db.Send(ctx), `UPDATE client_ops
		SET updated_at = now()
		WHERE id = $1
		  AND kind = 'message'
		  AND state = 'pending'
		  AND result IS NULL
		  AND updated_at = $2
		  AND updated_at < now() - make_interval(secs => $3)
		  AND NOT EXISTS (SELECT 1 FROM sent_messages WHERE client_msg_id = $1::text)
		RETURNING updated_at`,
		id, expectedUpdatedAt, staleAfter.Seconds()).Scan(&nextUpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return nextUpdatedAt, true, nil
}

// ClientOp loads a client operation receipt by ID; returns nil, nil when absent.
func (s *Store) ClientOp(ctx context.Context, id string) (*ClientOp, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	var op ClientOp
	err = exec.QueryRow(ctx, `SELECT id::text, device_id, kind, target, digest, state, result, created_at, updated_at,
		CASE WHEN state = 'unknown' AND result IS NULL THEN recovered_at END
		FROM client_ops WHERE id = $1`, id).Scan(&op.ID, &op.DeviceID, &op.Kind, &op.Target, &op.Digest,
		&op.State, &op.Result, &op.CreatedAt, &op.UpdatedAt, &op.RecoveredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &op, nil
}

// FinishClientOp records the operation's outcome. Its executor writes it once: over a pending receipt, or over one the
// next hub's start made unknown before the executor got its answer (a slot switch behind the hub edge), so a retry
// reads the real outcome instead of unknown for good. A receipt finished already is left as it is.
func (s *Store) FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `UPDATE client_ops SET state = $2, result = $3, recovered_at = NULL, updated_at = now()
		WHERE id = $1 AND `+unfinishedClientOp, id, state, result)
	return err
}

// FinishClientOpFenced records the operation's outcome only if the pending receipt's updated_at still matches
// expectedUpdatedAt (preventing a stale executor from overwriting a receipt taken over via ClaimOrphanClientOp),
// or if a new hub slot's RecoverClientOps marked it unknown with no result yet. The latter branch deliberately
// leaves the recovery marker so the executor that switched slots away from can still finish.
func (s *Store) FinishClientOpFenced(ctx context.Context, id, state string, result json.RawMessage, expectedUpdatedAt time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	if expectedUpdatedAt.IsZero() {
		return true, s.FinishClientOp(ctx, id, state, result)
	}
	tag, err := exec.Exec(ctx, `UPDATE client_ops SET state = $2, result = $3, recovered_at = NULL, updated_at = now()
		WHERE id = $1 AND ((state = 'pending' AND updated_at = $4) OR (state = 'unknown' AND recovered_at IS NOT NULL AND result IS NULL))`,
		id, state, result, expectedUpdatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ConvergeClientOpFenced is the read-side convergence write. Unlike FinishClientOpFenced it never shares the
// recovered-unknown branch with a live executor: the predicate follows the snapshot state the reader saw. A pending
// snapshot matches only the same pending row and token, so a slot switch that just recovered the receipt cannot be
// sealed by an old read; an unknown-recovered snapshot matches only the exact recovered_at it observed, so a newer
// recovery is not killed. Returns false when the row changed first (an orphan takeover, a newer recovery or a
// terminal result).
func (s *Store) ConvergeClientOpFenced(ctx context.Context, id, state string, result json.RawMessage, expectedState string, expectedUpdatedAt time.Time, expectedRecoveredAt *time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE client_ops SET state = $2, result = $3, recovered_at = NULL, updated_at = now()
		WHERE id = $1 AND (
			($4 = 'pending' AND state = 'pending' AND updated_at = $5)
			OR ($4 = 'unknown' AND state = 'unknown' AND recovered_at = $6 AND result IS NULL)
		)`,
		id, state, result, expectedState, expectedUpdatedAt, expectedRecoveredAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ForgetClientOp drops an operation claimed and not finished, which did nothing: its retry runs it again. Like
// FinishClientOp it also takes one a hub's start made unknown while its executor still ran.
func (s *Store) ForgetClientOp(ctx context.Context, id string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `DELETE FROM client_ops WHERE id = $1 AND `+unfinishedClientOp, id)
	return err
}

// ForgetClientOpFenced drops an unfinished receipt only if its pending updated_at still matches expectedUpdatedAt
// (preventing a stale executor from deleting a receipt taken over via ClaimOrphanClientOp), or if a new hub slot's
// RecoverClientOps marked it unknown with no result yet.
func (s *Store) ForgetClientOpFenced(ctx context.Context, id string, expectedUpdatedAt time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	if expectedUpdatedAt.IsZero() {
		return true, s.ForgetClientOp(ctx, id)
	}
	tag, err := exec.Exec(ctx, `DELETE FROM client_ops
		WHERE id = $1 AND ((state = 'pending' AND updated_at = $2) OR (state = 'unknown' AND recovered_at IS NOT NULL AND result IS NULL))`,
		id, expectedUpdatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RecoverClientOps never retries operations whose executor disappeared during a restart. An executor that did not
// disappear (the slot switched away from, still finishing a request) may still write the outcome (FinishClientOp).
func (s *Store) RecoverClientOps(ctx context.Context) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, RecoverClientOpsSQL)
	return err
}

// CleanupClientOps deletes expired client operation receipts and, on HubSet databases,
// expired session start input echoes.
func (s *Store) CleanupClientOps(ctx context.Context, before time.Time) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	// Use the existing Hub cleanup cycle. Start input echoes only need the
	// one-day reconnect window, independently of the client operation TTL.
	if db.HasHubSet(exec) {
		if _, err := exec.Exec(ctx, `DELETE FROM session_start_echoes WHERE created_at <= now() - interval '1 day'`); err != nil {
			return err
		}
	}
	_, err = exec.Exec(ctx, `DELETE FROM client_ops WHERE created_at < $1`, before)
	return err
}

// SettleClientOps settles the receipts of kinds that are still unknown and whose result keeps the settle of manager
// with ref (the hub's to-do writes a manager answered as recorded but not yet delivered, #25289) to state, done or
// failed, and returns them. One settled already, or never answered that way, is left as it is.
func (s *Store) SettleClientOps(ctx context.Context, kinds []string, manager, ref, state string) ([]SettledOp, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `UPDATE client_ops SET state = $4, updated_at = now()
		WHERE state = 'unknown' AND kind = ANY($1) AND result->'settle'->>'manager' = $2 AND result->'settle'->>'ref' = $3
		RETURNING id::text, COALESCE(result->'settle'->>'todo', '')`, kinds, manager, ref, state)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SettledOp, error) {
		var op SettledOp
		return op, row.Scan(&op.ID, &op.Todo)
	})
}

// ReopenClientOp takes back a finished operation still in state, for one whose recorded answer says it did nothing (a
// message that reached no session): its retry runs it again. False when its state changed
// meanwhile (another retry took it first).
func (s *Store) ReopenClientOp(ctx context.Context, id, state string) (bool, error) {
	_, taken, err := s.ReopenClientOpFenced(ctx, id, state)
	return taken, err
}

// ReopenClientOpFenced reopens a finished operation and returns the new server-assigned updated_at fencing token.
func (s *Store) ReopenClientOpFenced(ctx context.Context, id, state string) (time.Time, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return time.Time{}, false, err
	}
	var nextUpdatedAt time.Time
	err = exec.QueryRow(ctx, `UPDATE client_ops SET state = 'pending', result = NULL, recovered_at = NULL, updated_at = now()
		WHERE id = $1 AND state = $2 AND state <> 'pending' RETURNING updated_at`, id, state).Scan(&nextUpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return nextUpdatedAt, true, nil
}

// ReclaimClientOp takes back an operation a restart left unknown, for a kind whose call may run again (a meeting's
// follow-up: its creation record makes nothing twice); false when it is not unknown (finished, or taken already).
func (s *Store) ReclaimClientOp(ctx context.Context, id string) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE client_ops SET state = 'pending', updated_at = now() WHERE id = $1 AND state = 'unknown'`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
