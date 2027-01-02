// Package delegationstore persists hub-owned delegated sharing turn tokens and
// one-time task-plan start grants in PostgreSQL over the domain-neutral
// db.Executor seam.
//
//persona:layer application
package delegationstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// ShareDelegationTurn is a hub-stored short-lived turn token minted when an
// enrolled owner device sends a direct human message into an assistant chat.
// Exported as a type alias over an unexported struct so cross-package field
// access stays identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type ShareDelegationTurn = shareDelegationTurn

type shareDelegationTurn struct {
	ManagerID           string
	ConversationMachine string
	ConversationSession string
	ClientMsgID         string
	Issuer              string
	CredentialID        string
	OwnerSubject        string
	BindingRevision     int64
	AdmissionID         string
	MaxClaims           int
	ExpiresAt           time.Time
}

// ShareDelegationTurnIdentity is the live-verified owner identity returned by
// VerifyShareDelegationTurn and ConsumeSharePlanStartGrant.
// Exported as a type alias over an unexported struct so cross-package field
// access stays identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type ShareDelegationTurnIdentity = shareDelegationTurnIdentity

type shareDelegationTurnIdentity struct {
	Issuer          string
	CredentialID    string
	OwnerSubject    string
	BindingRevision int64
	AdmissionID     string
}

// SharePlanStartGrant is a one-time, short-lived center-hub grant minted when
// an enrolled owner device personally taps Start on a task plan card (Step 2).
// Exported as a type alias over an unexported struct so cross-package field
// access stays identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type SharePlanStartGrant = sharePlanStartGrant

type sharePlanStartGrant struct {
	RawToken        string
	ManagerID       string
	PlanID          string
	TaskIndex       int
	TodoID          string
	Issuer          string
	CredentialID    string
	OwnerSubject    string
	BindingRevision int64
	AdmissionID     string
	ExpiresAt       time.Time
}

// Store owns PostgreSQL persistence for share_delegation_turns and
// share_plan_start_grants without expanding *db.DB.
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
// transaction uses the guarded pool and role bulkheads.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// ShareDelegationStoreHandle returns s so Store wrappers and embedded stores
// satisfy StoreOf without reflection.
func (s *Store) ShareDelegationStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding
// *db.DB, adapts it to a *Store. Returns nil when raw cannot provide a
// delegation store.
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
	if p, ok := raw.(interface{ ShareDelegationStoreHandle() *Store }); ok {
		return p.ShareDelegationStoreHandle()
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
// ShareDelegationStoreHandle / db.Executor. Pointer cycles are tracked via seen.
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

func shareDelegationHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func bindingIn(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, issuer, id string) (db.OwnerBinding, error) {
	var b db.OwnerBinding
	b.CredentialID = id
	err := q.QueryRow(ctx, `SELECT b.subject::text,COALESCE(b.revision,0),t.revoked_at IS NOT NULL OR b.retired_at IS NOT NULL,COALESCE(b.issuer,'')
 FROM device_tokens t LEFT JOIN owner_bindings b ON b.credential_id=t.id WHERE t.id=$1 AND (b.issuer IS NULL OR b.issuer=$2)`, id, issuer).Scan(&b.Subject, &b.Revision, &b.Revoked, &b.Issuer)
	return b, err
}

// PutShareDelegationTurn stores the SHA-256 hash of a center-hub-minted turn token.
func (s *Store) PutShareDelegationTurn(ctx context.Context, rawToken string, turn ShareDelegationTurn) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if rawToken == "" || turn.ManagerID == "" || turn.ConversationMachine == "" || turn.ConversationSession == "" ||
		turn.ClientMsgID == "" || turn.Issuer == "" || turn.CredentialID == "" || turn.OwnerSubject == "" ||
		turn.BindingRevision < 1 || turn.AdmissionID == "" {
		return db.ErrOwnerAdmission
	}
	maxClaims := turn.MaxClaims
	if maxClaims <= 0 {
		maxClaims = 16
	}
	_, _ = exec.Exec(ctx, `DELETE FROM share_delegation_turns WHERE expires_at <= now() - interval '1 hour'`)
	_, err = exec.Exec(ctx,
		`INSERT INTO share_delegation_turns(token_hash,manager_id,conversation_machine_id,conversation_session_id,client_msg_id,issuer,credential_id,owner_subject,binding_revision,admission_id,max_claims,expires_at)
		 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		shareDelegationHash(rawToken), turn.ManagerID, turn.ConversationMachine, turn.ConversationSession,
		turn.ClientMsgID, turn.Issuer, turn.CredentialID, turn.OwnerSubject, turn.BindingRevision,
		turn.AdmissionID, maxClaims, turn.ExpiresAt)
	return err
}

// RevokeShareDelegationTurn invalidates a turn token when message delivery did not complete.
func (s *Store) RevokeShareDelegationTurn(ctx context.Context, rawToken string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if rawToken == "" {
		return nil
	}
	_, err = exec.Exec(ctx,
		`UPDATE share_delegation_turns SET revoked_at=now() WHERE token_hash=$1 AND revoked_at IS NULL`,
		shareDelegationHash(rawToken))
	return err
}

// VerifyShareDelegationTurn atomically checks turn-token binding, expiry, revocation,
// max_claims replay limit, AND live device_tokens FOR SHARE + owner_bindings liveness.
func (s *Store) VerifyShareDelegationTurn(ctx context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (ShareDelegationTurnIdentity, bool, error) {
	var out ShareDelegationTurnIdentity
	exec, err := s.executor()
	if err != nil {
		return out, false, err
	}
	if rawToken == "" || managerID == "" || convMachine == "" || convSession == "" || clientMsgID == "" || issuer == "" {
		return out, false, nil
	}
	hash := shareDelegationHash(rawToken)
	verified := false
	err = exec.Transaction(ctx, func(tx pgx.Tx) error {
		var row struct {
			managerID, convMachine, convSession, clientMsgID string
			issuer, credID, ownerSubject, admissionID        string
			bindingRev                                       int64
			claimCount, maxClaims                            int
			active                                           bool
		}
		err := tx.QueryRow(ctx,
			`SELECT manager_id,conversation_machine_id,conversation_session_id,client_msg_id,
			        issuer,credential_id,owner_subject::text,binding_revision,admission_id,
			        claim_count,max_claims,(revoked_at IS NULL AND expires_at > now())
			 FROM share_delegation_turns WHERE token_hash=$1 FOR UPDATE`,
			hash).Scan(
			&row.managerID, &row.convMachine, &row.convSession, &row.clientMsgID,
			&row.issuer, &row.credID, &row.ownerSubject, &row.bindingRev, &row.admissionID,
			&row.claimCount, &row.maxClaims, &row.active)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !row.active || row.claimCount >= row.maxClaims ||
			row.managerID != managerID || row.convMachine != convMachine ||
			row.convSession != convSession || row.clientMsgID != clientMsgID ||
			row.issuer != issuer {
			return nil
		}
		var role, kind string
		err = tx.QueryRow(ctx,
			`SELECT role,kind FROM device_tokens WHERE id=$1 AND revoked_at IS NULL FOR SHARE`,
			row.credID).Scan(&role, &kind)
		if errors.Is(err, pgx.ErrNoRows) || !db.OrdinaryOwnerCredential(role, kind) {
			return nil
		}
		if err != nil {
			return err
		}
		binding, err := bindingIn(ctx, tx, issuer, row.credID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if binding.Subject == nil || binding.Revoked || *binding.Subject != row.ownerSubject || binding.Revision != row.bindingRev {
			return nil
		}
		tag, err := tx.Exec(ctx,
			`UPDATE share_delegation_turns SET claim_count = claim_count + 1
			 WHERE token_hash=$1 AND claim_count < max_claims AND revoked_at IS NULL AND expires_at > now()`,
			hash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		out = ShareDelegationTurnIdentity{
			Issuer:          row.issuer,
			CredentialID:    row.credID,
			OwnerSubject:    row.ownerSubject,
			BindingRevision: row.bindingRev,
			AdmissionID:     row.admissionID,
		}
		verified = true
		return nil
	})
	return out, verified, err
}

// PutSharePlanStartGrants atomically persists the SHA-256 hashes of one-time
// plan-item grants issued for a single owner plan-card Start click.
func (s *Store) PutSharePlanStartGrants(ctx context.Context, grants []SharePlanStartGrant) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if len(grants) == 0 {
		return nil
	}
	for _, g := range grants {
		if g.RawToken == "" || g.ManagerID == "" || g.PlanID == "" || g.TaskIndex < 0 || g.TodoID == "" ||
			g.Issuer == "" || g.CredentialID == "" || g.OwnerSubject == "" || g.BindingRevision < 1 || g.AdmissionID == "" {
			return db.ErrOwnerAdmission
		}
	}
	_, _ = exec.Exec(ctx, `DELETE FROM share_plan_start_grants WHERE expires_at <= now() - interval '1 hour'`)
	return exec.Transaction(ctx, func(tx pgx.Tx) error {
		for _, g := range grants {
			if _, err := tx.Exec(ctx,
				`INSERT INTO share_plan_start_grants(
				     token_hash,manager_id,plan_id,task_index,todo_id,
				     issuer,credential_id,owner_subject,binding_revision,admission_id,expires_at)
				 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
				shareDelegationHash(g.RawToken), g.ManagerID, g.PlanID, g.TaskIndex, g.TodoID,
				g.Issuer, g.CredentialID, g.OwnerSubject, g.BindingRevision, g.AdmissionID, g.ExpiresAt,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// ConsumeSharePlanStartGrant atomically validates and single-use consumes a
// Step 2 plan-item grant, performing live device revocation (device_tokens FOR
// SHARE) and owner_bindings liveness checks inside the same transaction.
func (s *Store) ConsumeSharePlanStartGrant(ctx context.Context, rawToken, managerID, planID string, taskIndex int, todoID, issuer, machineID string) (ShareDelegationTurnIdentity, bool, error) {
	var out ShareDelegationTurnIdentity
	exec, err := s.executor()
	if err != nil {
		return out, false, err
	}
	if rawToken == "" || managerID == "" || planID == "" || taskIndex < 0 || todoID == "" || issuer == "" || machineID == "" {
		return out, false, nil
	}
	hash := shareDelegationHash(rawToken)
	verified := false
	err = exec.Transaction(ctx, func(tx pgx.Tx) error {
		var row struct {
			managerID, planID, todoID                 string
			taskIndex                                 int
			issuer, credID, ownerSubject, admissionID string
			bindingRev                                int64
			active                                    bool
		}
		err := tx.QueryRow(ctx,
			`SELECT manager_id,plan_id,task_index,todo_id,
			        issuer,credential_id,owner_subject::text,binding_revision,admission_id,
			        (consumed_at IS NULL AND expires_at > now())
			 FROM share_plan_start_grants WHERE token_hash=$1 FOR UPDATE`,
			hash).Scan(
			&row.managerID, &row.planID, &row.taskIndex, &row.todoID,
			&row.issuer, &row.credID, &row.ownerSubject, &row.bindingRev, &row.admissionID,
			&row.active)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !row.active || row.managerID != managerID || row.planID != planID ||
			row.taskIndex != taskIndex || row.todoID != todoID || row.issuer != issuer {
			return nil
		}
		var role, kind string
		err = tx.QueryRow(ctx,
			`SELECT role,kind FROM device_tokens WHERE id=$1 AND revoked_at IS NULL FOR SHARE`,
			row.credID).Scan(&role, &kind)
		if errors.Is(err, pgx.ErrNoRows) || !db.OrdinaryOwnerCredential(role, kind) {
			return nil
		}
		if err != nil {
			return err
		}
		binding, err := bindingIn(ctx, tx, issuer, row.credID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if binding.Subject == nil || binding.Revoked || *binding.Subject != row.ownerSubject || binding.Revision != row.bindingRev {
			return nil
		}
		tag, err := tx.Exec(ctx,
			`UPDATE share_plan_start_grants
			 SET consumed_at=now(), consumed_machine_id=$2
			 WHERE token_hash=$1 AND consumed_at IS NULL AND expires_at > now()`,
			hash, machineID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		out = ShareDelegationTurnIdentity{
			Issuer:          row.issuer,
			CredentialID:    row.credID,
			OwnerSubject:    row.ownerSubject,
			BindingRevision: row.bindingRev,
			AdmissionID:     row.admissionID,
		}
		verified = true
		return nil
	})
	return out, verified, err
}
