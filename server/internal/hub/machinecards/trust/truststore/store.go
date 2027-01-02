// Package truststore persists machine trust state, link credential revocation,
// and machine/link-switch audit rows in PostgreSQL over the domain-neutral
// db.Executor seam.
//
//persona:layer application
package truststore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// Machine trust (migrations/0413_machine_trust.sql): no row is a confirmed computer.

const (
	TrustPending   = "pending"
	TrustConfirmed = "confirmed"
)

// endedNow matches internal/db's pair-code revocation expiry ($2: the hub's time.Now()),
// never later than the expiry it already had and over by both the database's and hub's clocks.
const endedNow = `LEAST(expires_at, now(), $2)`

// Exported type aliases over unexported records keep JSON tags and cross-package
// field access identical to the migrated internal/db shapes while keeping
// app-exported-record at zero.
type (
	PendingMachine = pendingMachine
	LinkSwitchRow  = linkSwitchRow
	MachineAudit   = machineAudit
)

// pendingMachine is a computer waiting for the user to say it is theirs.
type pendingMachine struct {
	ID        string
	AddedBy   string
	CreatedAt time.Time
}

// linkSwitchRow is one row of a computer's audit about switching it to Persona Link (action link_switch): the
// manager's operation id, its step (begin, begun, succeeded, rolled_back, begin_failed), the hash of the switch's
// pairing code once it has one (not a secret), who wrote it (manager:<id>) and when.
type linkSwitchRow struct {
	Operation string
	Step      string
	PairHash  string
	Actor     string
	At        time.Time
}

// machineAudit is one row of a computer's audit.
type machineAudit struct {
	MachineID string          `json:"machine_id"`
	Action    string          `json:"action"`
	Actor     string          `json:"actor"`
	Detail    json.RawMessage `json:"detail"`
	At        time.Time       `json:"at"`
}

const linkSwitchRows = `SELECT COALESCE(detail->>'operation', ''), COALESCE(detail->>'step', ''), COALESCE(detail->>'pair_hash', ''),
	actor, at FROM machine_audit WHERE machine_id = $1 AND action = 'link_switch'`

func scanLinkSwitchRow(r pgx.CollectableRow) (LinkSwitchRow, error) {
	var l LinkSwitchRow
	err := r.Scan(&l.Operation, &l.Step, &l.PairHash, &l.Actor, &l.At)
	return l, err
}

// Store owns PostgreSQL persistence for machine_trust and machine_audit without
// expanding *db.DB.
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

// TrustStoreHandle returns s so Store wrappers and embedded stores satisfy
// StoreOf without reflection.
func (s *Store) TrustStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding *db.DB,
// adapts it to a *Store. Returns nil when raw cannot provide a trust store.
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
	if p, ok := raw.(interface{ TrustStoreHandle() *Store }); ok {
		return p.TrustStoreHandle()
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
// anonymous struct/interface fields without declaring TrustStoreHandle /
// db.Executor. Pointer cycles are tracked via seen so self-referential wrappers
// terminate safely.
func embeddedDB(raw any) *db.DB {
	return embeddedDBValue(reflect.ValueOf(raw), make(map[uintptr]bool))
}

func embeddedDBValue(rv reflect.Value, seen map[uintptr]bool) *db.DB {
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
			if seen[ptr] {
				return nil
			}
			seen[ptr] = true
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

// PendingMachines are the computers not confirmed yet, oldest first.
func (s *Store) PendingMachines(ctx context.Context) ([]PendingMachine, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT machine_id, added_by, created_at FROM machine_trust
		WHERE state = $1 ORDER BY created_at, machine_id`, TrustPending)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PendingMachine, error) {
		var p PendingMachine
		err := r.Scan(&p.ID, &p.AddedBy, &p.CreatedAt)
		return p, err
	})
}

// SetMachinePending marks a computer pending (added by a device: actor), starting its day again.
func (s *Store) SetMachinePending(ctx context.Context, id, actor string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `INSERT INTO machine_trust (machine_id, state, added_by) VALUES ($1, $2, $3)
		ON CONFLICT (machine_id) DO UPDATE SET state = $2, added_by = $3, created_at = now(), confirmed_at = NULL`,
		id, TrustPending, actor)
	return err
}

// ConfirmMachine makes a pending computer confirmed; false when it was not pending.
func (s *Store) ConfirmMachine(ctx context.Context, id string) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE machine_trust SET state = $2, confirmed_at = now() WHERE machine_id = $1 AND state = $3`,
		id, TrustConfirmed, TrustPending)
	return tag.RowsAffected() > 0, err
}

// ForgetMachineTrust drops a computer's row (it was rejected or removed).
func (s *Store) ForgetMachineTrust(ctx context.Context, id string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `DELETE FROM machine_trust WHERE machine_id = $1`, id)
	return err
}

// RevokeMachineCredentials revokes every live Persona Link credential bound to the machine and expires its unused
// pairing codes; the ids revoked. Role link only: a peer hub's credential binds that hub's id in the same column.
func (s *Store) RevokeMachineCredentials(ctx context.Context, machine string) ([]string, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	var ids []string
	err = exec.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE pair_tokens SET expires_at = `+endedNow+`
			WHERE machine_id = $1 AND used_at IS NULL AND expires_at > LEAST(now(), $2)`, machine, time.Now()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE device_tokens SET revoked_at = now() WHERE machine_id = $1 AND role = 'link' AND revoked_at IS NULL RETURNING id`, machine)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := db.DropDeviceRowsTx(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	return ids, err
}

// MachineLinkInUse: the machine has a live Persona Link credential, or a pairing code for one not used yet and not
// over by either clock (the hub's or the database's: the codes RevokeMachineCredentials expires). Role link only, as
// there.
func (s *Store) MachineLinkInUse(ctx context.Context, machine string) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	if machine == "" {
		return false, errors.New("machine is required")
	}
	var inUse bool
	err = exec.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM device_tokens WHERE machine_id = $1 AND role = 'link' AND revoked_at IS NULL)
		OR EXISTS (SELECT 1 FROM pair_tokens WHERE machine_id = $1 AND used_at IS NULL AND expires_at > LEAST(now(), $2))`,
		machine, time.Now()).Scan(&inUse)
	return inUse, err
}

// LinkSwitchLatest is the machine's latest link_switch row (nil: it never switched): the switch that counts now.
func (s *Store) LinkSwitchLatest(ctx context.Context, machine string) (*LinkSwitchRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if machine == "" {
		return nil, errors.New("machine is required")
	}
	rows, err := exec.Query(ctx, linkSwitchRows+` ORDER BY id DESC LIMIT 1`, machine)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanLinkSwitchRow)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// LinkSwitchHistory is operation's link_switch rows of the machine, oldest first (none: it never began there).
func (s *Store) LinkSwitchHistory(ctx context.Context, machine, operation string) ([]LinkSwitchRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if machine == "" || operation == "" {
		return nil, errors.New("machine and operation are required")
	}
	rows, err := exec.Query(ctx, linkSwitchRows+` AND detail->>'operation' = $2 ORDER BY id`, machine, operation)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLinkSwitchRow)
}

// AddMachineAudit records what happened to a computer's trust. Never a credential.
func (s *Store) AddMachineAudit(ctx context.Context, machine, action, actor string, detail json.RawMessage) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if len(detail) == 0 {
		detail = json.RawMessage(`{}`)
	}
	_, err = exec.Exec(ctx, `INSERT INTO machine_audit (machine_id, action, actor, detail) VALUES ($1, $2, $3, $4)`,
		machine, action, actor, []byte(detail))
	return err
}

// MachineAudits is a computer's audit, oldest first.
func (s *Store) MachineAudits(ctx context.Context, machine string) ([]MachineAudit, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT machine_id, action, actor, detail, at FROM machine_audit WHERE machine_id = $1 ORDER BY at, id`, machine)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MachineAudit, error) {
		var a MachineAudit
		var detail []byte
		err := r.Scan(&a.MachineID, &a.Action, &a.Actor, &detail, &a.At)
		a.Detail = detail
		return a, err
	})
}
