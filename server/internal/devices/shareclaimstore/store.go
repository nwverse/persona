// Package shareclaimstore persists manager-owned session sharing claim
// candidates, attribution audits, and task-plan share origins in PostgreSQL
// over the domain-neutral db.Executor seam.
//
//persona:layer application
package shareclaimstore

import (
	"context"
	"crypto/rand"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

const (
	// Actor kinds recorded in session_attribution_audit.actor_kind.
	AttributionActorAdmin           = "admin"
	AttributionActorCandidateDevice = "candidate_device"
	AttributionActorOwnerSelfClaim  = "owner_self_claim"

	// Standard audit reasons for owner-confirmed session attribution.
	AttributionReasonCandidateConfirmed = "candidate_confirmed"
	AttributionReasonOwnerSelfClaimed   = "owner_self_claimed"
)

var (
	ErrClaimNotFound = errors.New("claim candidate not found")
	ErrClaimChanged  = errors.New("claim candidate changed")
)

// SessionAttributionAudit is one append-only session ownership attribution or
// claim audit entry. Raw administrator session hashes are deliberately omitted
// from JSON serialization.
// Exported as a type alias over an unexported struct so JSON tags and
// cross-package field access stay identical to the migrated internal/db shape
// while keeping app-exported-record at zero.
type SessionAttributionAudit = sessionAttributionAudit

type sessionAttributionAudit struct {
	AuditID         string    `json:"audit_id"`
	Machine         string    `json:"machine_id"`
	SessionID       string    `json:"session_id"`
	Issuer          string    `json:"-"`
	Subject         string    `json:"owner_subject"`
	ActorKind       string    `json:"actor_kind"`
	CredentialID    string    `json:"credential_id,omitempty"`
	BindingRevision int64     `json:"binding_revision,omitempty"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

// SessionShareClaimCandidate is a pending-claim sharing candidate recorded for
// a newly created delegated Agent session. It never grants sharing rights until
// confirmed by the candidate's own enrolled device via ConfirmSessionClaim.
// Exported as a type alias over an unexported struct so cross-package field
// access stays identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type SessionShareClaimCandidate = sessionShareClaimCandidate

type sessionShareClaimCandidate struct {
	Machine          string
	SessionID        string
	Issuer           string
	CandidateSubject string
	Incarnation      string
	Generation       string
	CreationID       string
	RecordedAt       time.Time
}

// TaskPlanShareOrigin records the verified owner who originated a task plan so
// another owner clicking Start on that plan card cannot claim its sessions.
// Exported as a type alias over an unexported struct so cross-package field
// access stays identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type TaskPlanShareOrigin = taskPlanShareOrigin

type taskPlanShareOrigin struct {
	PlanID       string
	Issuer       string
	OwnerSubject string
	CreatedAt    time.Time
}

// Store owns PostgreSQL persistence for session_share_claim_intents,
// session_share_claim_candidates, session_attribution_audit, and
// task_plan_share_origins without expanding *db.DB.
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

// ShareClaimStoreHandle returns s so Store wrappers and embedded stores satisfy
// StoreOf without reflection.
func (s *Store) ShareClaimStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding
// *db.DB, adapts it to a *Store. Returns nil when raw cannot provide a share
// claim store.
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
	if p, ok := raw.(interface{ ShareClaimStoreHandle() *Store }); ok {
		return p.ShareClaimStoreHandle()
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
// ShareClaimStoreHandle / db.Executor. Pointer cycles are tracked via seen.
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

// BeginSessionCreationCandidate records a pending-claim creation intent in
// session_share_claim_intents (physically isolated from session_creation_intents).
func (s *Store) BeginSessionCreationCandidate(ctx context.Context, machine string, caller devicewire.Caller, authority devicewire.ShareAuthority) (db.SessionCreationIntent, error) {
	var intent db.SessionCreationIntent
	exec, err := s.executor()
	if err != nil {
		return intent, err
	}
	if caller.Kind != devicewire.CallerKindDevice || caller.OwnerSubject == "" || caller.Issuer == "" ||
		caller.Issuer != authority.Issuer || machine != authority.Machine || authority.Generation == "" {
		return intent, db.ErrOwnerAdmission
	}
	intent.CreationID, intent.Incarnation = rand.Text(), rand.Text()
	_, err = exec.Exec(ctx,
		`INSERT INTO session_share_claim_intents(creation_id,machine_id,issuer,candidate_subject,assignment_generation,incarnation)
		 VALUES($1,$2,$3,$4,$5,$6)`,
		intent.CreationID, machine, caller.Issuer, caller.OwnerSubject, authority.Generation, intent.Incarnation)
	return intent, err
}

// SessionShareClaimCandidate reads the pending-claim candidate for (machine, session), or nil if none exists.
func (s *Store) SessionShareClaimCandidate(ctx context.Context, machine, session string) (*SessionShareClaimCandidate, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	var c SessionShareClaimCandidate
	err = exec.QueryRow(ctx,
		`SELECT machine_id,session_id,issuer,candidate_subject::text,incarnation,assignment_generation,creation_id,recorded_at
		 FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2`,
		machine, session).Scan(&c.Machine, &c.SessionID, &c.Issuer, &c.CandidateSubject, &c.Incarnation, &c.Generation, &c.CreationID, &c.RecordedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// AdminSessionClaimCandidates returns bounded pending-claim candidate rows for
// one authority (optionally narrowed to a single machine) in a single query,
// excluding sessions that already have immutable ownership.
func (s *Store) AdminSessionClaimCandidates(ctx context.Context, issuer, machine string) ([]SessionShareClaimCandidate, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if issuer == "" {
		return []SessionShareClaimCandidate{}, nil
	}
	var rows pgx.Rows
	if machine != "" {
		rows, err = exec.Query(ctx,
			`SELECT c.machine_id,c.session_id,c.issuer,c.candidate_subject::text,c.incarnation,c.assignment_generation,c.creation_id,c.recorded_at
			 FROM session_share_claim_candidates c
			 WHERE c.issuer=$1 AND c.machine_id=$2
			   AND NOT EXISTS (SELECT 1 FROM session_share_ownership o WHERE o.machine_id=c.machine_id AND o.session_id=c.session_id)
			 ORDER BY c.recorded_at DESC, c.session_id
			 LIMIT 5000`, issuer, machine)
	} else {
		rows, err = exec.Query(ctx,
			`SELECT c.machine_id,c.session_id,c.issuer,c.candidate_subject::text,c.incarnation,c.assignment_generation,c.creation_id,c.recorded_at
			 FROM session_share_claim_candidates c
			 WHERE c.issuer=$1
			   AND NOT EXISTS (SELECT 1 FROM session_share_ownership o WHERE o.machine_id=c.machine_id AND o.session_id=c.session_id)
			 ORDER BY c.recorded_at DESC, c.machine_id, c.session_id
			 LIMIT 5000`, issuer)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SessionShareClaimCandidate, error) {
		var c SessionShareClaimCandidate
		err := r.Scan(&c.Machine, &c.SessionID, &c.Issuer, &c.CandidateSubject, &c.Incarnation, &c.Generation, &c.CreationID, &c.RecordedAt)
		return c, err
	})
}

// ConfirmSessionClaim atomically promotes a pending-claim candidate to immutable
// session_share_ownership with a candidate_device audit row, serialized against
// AttributeSession via the same session advisory lock.
func (s *Store) ConfirmSessionClaim(ctx context.Context, machine, session string, caller devicewire.Caller, authority devicewire.ShareAuthority, incarnation, checkpoint string) (db.SessionShareOwnership, error) {
	var o db.SessionShareOwnership
	exec, err := s.executor()
	if err != nil {
		return o, err
	}
	if caller.Kind != devicewire.CallerKindDevice || caller.Issuer == "" || caller.OwnerSubject == "" ||
		caller.CredentialID == "" || caller.BindingRevision < 1 ||
		authority.Issuer != caller.Issuer || authority.Machine != machine || authority.Generation == "" ||
		incarnation == "" || checkpoint == "" {
		return o, db.ErrOwnerAdmission
	}
	err = exec.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, machine+"/"+session); err != nil {
			return err
		}
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_share_ownership WHERE machine_id=$1 AND session_id=$2)`, machine, session).Scan(&owned); err != nil {
			return err
		}
		if owned {
			return db.ErrEnrollmentConflict
		}
		var cand SessionShareClaimCandidate
		err := tx.QueryRow(ctx,
			`SELECT machine_id,session_id,issuer,candidate_subject::text,incarnation,assignment_generation,creation_id
			 FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2 FOR UPDATE`,
			machine, session).Scan(&cand.Machine, &cand.SessionID, &cand.Issuer, &cand.CandidateSubject, &cand.Incarnation, &cand.Generation, &cand.CreationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrClaimNotFound
		}
		if err != nil {
			return err
		}
		if cand.Issuer != caller.Issuer || cand.CandidateSubject != caller.OwnerSubject {
			return ErrClaimNotFound
		}
		if cand.Generation != authority.Generation || cand.Incarnation != incarnation {
			return ErrClaimChanged
		}
		var auditID string
		if err := tx.QueryRow(ctx,
			`INSERT INTO session_attribution_audit(machine,session_id,issuer,subject,administrator,reason,checkpoint_digest,actor_kind,credential_id,binding_revision)
			 VALUES($1,$2,$3,$4,'',$5,$6,$7,$8,$9) RETURNING id::text`,
			machine, session, cand.Issuer, cand.CandidateSubject, AttributionReasonCandidateConfirmed, checkpoint, AttributionActorCandidateDevice, string(caller.CredentialID), caller.BindingRevision).Scan(&auditID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO session_share_ownership(machine_id,session_id,issuer,owner_subject,incarnation,assignment_generation,creation_id,audit_id)
			 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
			machine, session, cand.Issuer, cand.CandidateSubject, cand.Incarnation, cand.Generation, cand.CreationID, auditID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2`, machine, session); err != nil {
			return err
		}
		o = db.SessionShareOwnership{
			Machine:     machine,
			SessionID:   session,
			Issuer:      cand.Issuer,
			Subject:     cand.CandidateSubject,
			Incarnation: cand.Incarnation,
			Generation:  cand.Generation,
			Revision:    1,
			AuditID:     auditID,
		}
		return nil
	})
	return o, err
}

// ConfirmOwnerSelfClaim atomically binds an unattributed Agent session to the
// sole hub owner's subject after sanitized preview confirmation from an enrolled
// device, writing an owner_self_claim audit row. Serialized against
// AttributeSession and ConfirmSessionClaim via the same session advisory lock.
func (s *Store) ConfirmOwnerSelfClaim(ctx context.Context, machine, session string, caller devicewire.Caller, authority devicewire.ShareAuthority, incarnation, checkpoint string) (db.SessionShareOwnership, error) {
	var o db.SessionShareOwnership
	exec, err := s.executor()
	if err != nil {
		return o, err
	}
	if caller.Kind != devicewire.CallerKindDevice || !caller.SingleOwnerSelfClaim ||
		caller.Issuer == "" || caller.OwnerSubject == "" ||
		caller.CredentialID == "" || caller.BindingRevision < 1 ||
		authority.Issuer != caller.Issuer || authority.Machine != machine || authority.Generation == "" ||
		incarnation == "" || checkpoint == "" {
		return o, db.ErrOwnerAdmission
	}
	err = exec.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, machine+"/"+session); err != nil {
			return err
		}
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_share_ownership WHERE machine_id=$1 AND session_id=$2)`, machine, session).Scan(&owned); err != nil {
			return err
		}
		if owned {
			return db.ErrEnrollmentConflict
		}
		var hasCandidate bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2)`, machine, session).Scan(&hasCandidate); err != nil {
			return err
		}
		if hasCandidate {
			return ErrClaimChanged
		}
		var auditID string
		if err := tx.QueryRow(ctx,
			`INSERT INTO session_attribution_audit(machine,session_id,issuer,subject,administrator,reason,checkpoint_digest,actor_kind,credential_id,binding_revision)
			 VALUES($1,$2,$3,$4,'',$5,$6,$7,$8,$9) RETURNING id::text`,
			machine, session, caller.Issuer, caller.OwnerSubject, AttributionReasonOwnerSelfClaimed, checkpoint, AttributionActorOwnerSelfClaim, string(caller.CredentialID), caller.BindingRevision).Scan(&auditID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO session_share_ownership(machine_id,session_id,issuer,owner_subject,incarnation,assignment_generation,audit_id)
			 VALUES($1,$2,$3,$4,$5,$6,$7)`,
			machine, session, caller.Issuer, caller.OwnerSubject, incarnation, authority.Generation, auditID); err != nil {
			return err
		}
		o = db.SessionShareOwnership{
			Machine:     machine,
			SessionID:   session,
			Issuer:      caller.Issuer,
			Subject:     caller.OwnerSubject,
			Incarnation: incarnation,
			Generation:  authority.Generation,
			Revision:    1,
			AuditID:     auditID,
		}
		return nil
	})
	return o, err
}

// AdminSessionAttributionAudits returns bounded recent session attribution and
// self-claim audit rows for issuer (optionally filtered to one machine), ordered
// newest first.
func (s *Store) AdminSessionAttributionAudits(ctx context.Context, issuer, machine string) ([]SessionAttributionAudit, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if issuer == "" {
		return []SessionAttributionAudit{}, nil
	}
	var rows pgx.Rows
	if machine != "" {
		rows, err = exec.Query(ctx,
			`SELECT id::text,machine,session_id,issuer,subject::text,actor_kind,credential_id,binding_revision,reason,created_at
			 FROM session_attribution_audit
			 WHERE issuer=$1 AND machine=$2
			 ORDER BY created_at DESC, id DESC
			 LIMIT 100`, issuer, machine)
	} else {
		rows, err = exec.Query(ctx,
			`SELECT id::text,machine,session_id,issuer,subject::text,actor_kind,credential_id,binding_revision,reason,created_at
			 FROM session_attribution_audit
			 WHERE issuer=$1
			 ORDER BY created_at DESC, id DESC
			 LIMIT 100`, issuer)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SessionAttributionAudit, error) {
		var a SessionAttributionAudit
		err := r.Scan(&a.AuditID, &a.Machine, &a.SessionID, &a.Issuer, &a.Subject, &a.ActorKind, &a.CredentialID, &a.BindingRevision, &a.Reason, &a.CreatedAt)
		return a, err
	})
}

// PutTaskPlanShareOrigin records the verified owner who originated a task plan.
func (s *Store) PutTaskPlanShareOrigin(ctx context.Context, planID, issuer, ownerSubject string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if planID == "" || issuer == "" || ownerSubject == "" {
		return nil
	}
	_, err = exec.Exec(ctx,
		`INSERT INTO task_plan_share_origins(plan_id,issuer,owner_subject)
		 VALUES($1,$2,$3) ON CONFLICT(plan_id) DO NOTHING`,
		planID, issuer, ownerSubject)
	return err
}

// TaskPlanShareOrigin reads the recorded owner origin for planID, or nil if none was recorded.
func (s *Store) TaskPlanShareOrigin(ctx context.Context, planID string) (*TaskPlanShareOrigin, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if planID == "" {
		return nil, nil
	}
	var o TaskPlanShareOrigin
	err = exec.QueryRow(ctx,
		`SELECT plan_id,issuer,owner_subject::text,created_at FROM task_plan_share_origins WHERE plan_id=$1`,
		planID).Scan(&o.PlanID, &o.Issuer, &o.OwnerSubject, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}
