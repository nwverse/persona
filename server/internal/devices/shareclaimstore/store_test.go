package shareclaimstore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openClaimsTestDB(t *testing.T) (*db.DB, *Store) {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d, NewFromDB(d)
}

type shareClaimStoreProvider struct{ s *Store }

func (p shareClaimStoreProvider) ShareClaimStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct {
	*db.DB
}

type nestedEmbeddedDBWrapper struct {
	*embeddedDBWrapper
}

type dbOverrideLikeWrapper struct {
	*db.DB
	over any
}

type cyclicEmbeddedWrapper struct {
	*cyclicEmbeddedWrapper
}

type customOriginFake struct {
	called bool
}

func (c *customOriginFake) TaskPlanShareOrigin(_ context.Context, planID string) (*TaskPlanShareOrigin, error) {
	c.called = true
	return &TaskPlanShareOrigin{PlanID: planID, Issuer: "iss", OwnerSubject: "sub"}, nil
}

type typedNilExecutor struct{}

func (*typedNilExecutor) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (*typedNilExecutor) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, nil }
func (*typedNilExecutor) QueryRow(context.Context, string, ...any) pgx.Row        { return nil }
func (*typedNilExecutor) Transaction(context.Context, func(pgx.Tx) error) error   { return nil }
func (*typedNilExecutor) TransactionContext(context.Context, func(context.Context, pgx.Tx) error) error {
	return nil
}
func (*typedNilExecutor) ReadSnapshot(context.Context, func(pgx.Tx) error) error { return nil }
func (*typedNilExecutor) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

func TestStoreOf(t *testing.T) {
	if got := StoreOf(nil); got != nil {
		t.Fatalf("StoreOf(nil) = %v, want nil", got)
	}
	var nilStore *Store
	if got := StoreOf(nilStore); got != nil {
		t.Fatalf("StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	var nilDB *db.DB
	if got := StoreOf(nilDB); got != nil {
		t.Fatalf("StoreOf((*db.DB)(nil)) = %v, want nil", got)
	}
	var nilHandle *db.SQLHandle
	if got := StoreOf(nilHandle); got != nil {
		t.Fatalf("StoreOf((*db.SQLHandle)(nil)) = %v, want nil", got)
	}
	var nilExec *typedNilExecutor
	if got := StoreOf(nilExec); got != nil {
		t.Fatalf("StoreOf((*typedNilExecutor)(nil)) = %v, want nil", got)
	}
	var nilWrapper *embeddedDBWrapper
	if got := StoreOf(nilWrapper); got != nil {
		t.Fatalf("StoreOf((*embeddedDBWrapper)(nil)) = %v, want nil", got)
	}
	if got := StoreOf(&embeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&embeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&nestedEmbeddedDBWrapper{nil}) = %v, want nil", got)
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{}}); got != nil {
		t.Fatalf("StoreOf(&nestedEmbeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	cyclic := &cyclicEmbeddedWrapper{}
	cyclic.cyclicEmbeddedWrapper = cyclic
	if got := StoreOf(cyclic); got != nil {
		t.Fatalf("StoreOf(cyclic) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(shareClaimStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(&embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}}); got == nil {
		t.Fatal("StoreOf(nestedEmbeddedDBWrapper) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}}); got == nil {
		t.Fatal("StoreOf(dbOverrideLikeWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(dbOverrideLikeWrapper{over: struct{}{}}); got != nil {
		t.Fatalf("StoreOf(dbOverrideLikeWrapper{DB: nil}) = %v, want nil", got)
	}
	h := db.NewExecutor(&db.DB{})
	if got := StoreOf(h); got == nil {
		t.Fatal("StoreOf(db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&h); got == nil {
		t.Fatal("StoreOf(*db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&typedNilExecutor{}); got == nil {
		t.Fatal("StoreOf(&typedNilExecutor{}) = nil, want non-nil adapted *Store")
	}
}

func TestResolve(t *testing.T) {
	type originReader interface {
		TaskPlanShareOrigin(context.Context, string) (*TaskPlanShareOrigin, error)
	}
	if got, ok := Resolve[originReader](nil); ok || got != nil {
		t.Fatalf("Resolve(nil) = (%v, %v), want (nil, false)", got, ok)
	}
	var nilFake *customOriginFake
	if got, ok := Resolve[originReader](nilFake); ok || got != nil {
		t.Fatalf("Resolve((*customOriginFake)(nil)) = (%v, %v), want (nil, false)", got, ok)
	}
	var nilDB *db.DB
	if got, ok := Resolve[originReader](nilDB); ok || got != nil {
		t.Fatalf("Resolve((*db.DB)(nil)) = (%v, %v), want (nil, false)", got, ok)
	}
	cyclic := &cyclicEmbeddedWrapper{}
	cyclic.cyclicEmbeddedWrapper = cyclic
	if got, ok := Resolve[originReader](cyclic); ok || got != nil {
		t.Fatalf("Resolve(cyclic) = (%v, %v), want (nil, false)", got, ok)
	}
	if got, ok := Resolve[originReader]("unrelated"); ok || got != nil {
		t.Fatalf("Resolve(string) = (%v, %v), want (nil, false)", got, ok)
	}

	fake := &customOriginFake{}
	gotFake, ok := Resolve[originReader](fake)
	if !ok || gotFake != fake {
		t.Fatalf("Resolve(customFake) = (%v, %v), want (%v, true)", gotFake, ok, fake)
	}
	orig, err := gotFake.TaskPlanShareOrigin(t.Context(), "plan-1")
	if err != nil || !fake.called || orig == nil || orig.PlanID != "plan-1" {
		t.Fatalf("customFake call = (%+v, %v, called=%v)", orig, err, fake.called)
	}

	s := NewFromDB(&db.DB{})
	if got, ok := Resolve[originReader](shareClaimStoreProvider{s: s}); !ok || got != s {
		t.Fatalf("Resolve(provider) = (%v, %v), want (%p, true)", got, ok, s)
	}
	if got, ok := Resolve[originReader](&db.DB{}); !ok || got == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want non-nil true", got, ok)
	}
	if got, ok := Resolve[originReader](&dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}}); !ok || got == nil {
		t.Fatalf("Resolve(dbOverrideLikeWrapper) = (%v, %v), want non-nil true", got, ok)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := t.Context()
	var nilExec *typedNilExecutor
	var nilHandle *db.SQLHandle
	caller := devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: "iss", CredentialID: "cred",
		OwnerSubject: "sub", BindingRevision: 1, AdmissionID: "adm", SingleOwnerSelfClaim: true,
	}
	auth := devicewire.ShareAuthority{Issuer: "iss", Machine: "m1", Generation: "gen-1"}
	cases := []struct {
		name  string
		store *Store
	}{
		{"nil_store", nil},
		{"zero_store", &Store{}},
		{"nil_db", NewFromDB(nil)},
		{"detached_db", NewFromDB(&db.DB{})},
		{"zero_sql_handle", New(db.SQLHandle{})},
		{"nil_sql_handle_ptr", New(nilHandle)},
		{"typed_nil_executor", New(nilExec)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.store.BeginSessionCreationCandidate(ctx, "m1", caller, auth); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("BeginSessionCreationCandidate err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.SessionShareClaimCandidate(ctx, "m1", "s1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("SessionShareClaimCandidate err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.AdminSessionClaimCandidates(ctx, "iss", "m1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("AdminSessionClaimCandidates err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.ConfirmSessionClaim(ctx, "m1", "s1", caller, auth, "inc-1", "ckpt-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ConfirmSessionClaim err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.ConfirmOwnerSelfClaim(ctx, "m1", "s1", caller, auth, "inc-1", "ckpt-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ConfirmOwnerSelfClaim err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.AdminSessionAttributionAudits(ctx, "iss", "m1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("AdminSessionAttributionAudits err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.PutTaskPlanShareOrigin(ctx, "plan-1", "iss", "sub"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("PutTaskPlanShareOrigin err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.TaskPlanShareOrigin(ctx, "plan-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("TaskPlanShareOrigin err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestCandidateCreationTriggerAndConfirmation(t *testing.T) {
	ctx := context.Background()
	rawDB, store := openClaimsTestDB(t)

	issuer := "issuer-" + rand.Text()
	machine := "m-" + rand.Text()
	gen := "gen-" + rand.Text()
	subjectA := "10000000-0000-4000-8000-000000000011"
	subjectB := "10000000-0000-4000-8000-000000000022"
	auth := devicewire.ShareAuthority{Issuer: issuer, Machine: machine, Generation: gen}
	callerA := devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		Issuer:          issuer,
		CredentialID:    "cred-a",
		OwnerSubject:    subjectA,
		BindingRevision: 1,
		AdmissionID:     "adm-a",
	}
	callerB := devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		Issuer:          issuer,
		CredentialID:    "cred-b",
		OwnerSubject:    subjectB,
		BindingRevision: 1,
		AdmissionID:     "adm-b",
	}

	// 1. BeginSessionCreationCandidate writes claim intent; node_sessions trigger
	// reconciles into session_share_claim_candidates and NEVER session_share_ownership.
	intent, err := store.BeginSessionCreationCandidate(ctx, machine, callerA, auth)
	if err != nil {
		t.Fatalf("BeginSessionCreationCandidate: %v", err)
	}
	sid := "sess-" + rand.Text()
	if err := rawDB.PutNodeSession(ctx, machine, sid, db.NodeSession{
		Launcher:       "claude",
		Cwd:            "/work",
		StartedAt:      time.Now().UTC(),
		CreationID:     intent.CreationID,
		Incarnation:    intent.Incarnation,
		TodoCreationID: "todo_claim1",
	}); err != nil {
		t.Fatalf("PutNodeSession: %v", err)
	}
	owner, err := rawDB.SessionShareOwner(ctx, machine, sid)
	if err != nil || owner != nil {
		t.Fatalf("candidate intent must NOT establish direct ownership: owner=%+v err=%v", owner, err)
	}
	cand, err := store.SessionShareClaimCandidate(ctx, machine, sid)
	if err != nil || cand == nil {
		t.Fatalf("expected reconciled claim candidate: cand=%+v err=%v", cand, err)
	}
	if cand.Issuer != issuer || cand.CandidateSubject != subjectA || cand.Incarnation != intent.Incarnation || cand.Generation != gen || cand.CreationID != intent.CreationID {
		t.Fatalf("unexpected candidate fields: %+v", cand)
	}

	// Verify TodoCreationID persisted immutably in node_model and MergeNodeSession matches.
	loaded, err := rawDB.NodeSessions(ctx, machine)
	if err != nil {
		t.Fatalf("NodeSessions: %v", err)
	}
	if loaded[sid].TodoCreationID != "todo_claim1" {
		t.Fatalf("TodoCreationID = %q, want todo_claim1", loaded[sid].TodoCreationID)
	}
	if err := rawDB.PutNodeSession(ctx, machine, sid, db.NodeSession{
		Launcher:       "claude",
		Cwd:            "/work",
		StartedAt:      time.Now().UTC(),
		TodoCreationID: "todo_mutated",
	}); err != nil {
		t.Fatalf("second PutNodeSession: %v", err)
	}
	loaded, err = rawDB.NodeSessions(ctx, machine)
	if err != nil {
		t.Fatalf("NodeSessions reload: %v", err)
	}
	if loaded[sid].TodoCreationID != "todo_claim1" {
		t.Fatalf("TodoCreationID mutated to %q, want immutable todo_claim1", loaded[sid].TodoCreationID)
	}

	// 2. Non-candidate B cannot confirm A's candidate.
	if _, err := store.ConfirmSessionClaim(ctx, machine, sid, callerB, auth, cand.Incarnation, "ckpt-1"); !errors.Is(err, ErrClaimNotFound) {
		t.Fatalf("non-candidate confirm err = %v, want ErrClaimNotFound", err)
	}

	// 3. Mismatched generation or incarnation must be rejected.
	wrongGen := auth
	wrongGen.Generation = "gen-rotated"
	if _, err := store.ConfirmSessionClaim(ctx, machine, sid, callerA, wrongGen, cand.Incarnation, "ckpt-1"); !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("stale generation confirm err = %v, want ErrClaimChanged", err)
	}
	if _, err := store.ConfirmSessionClaim(ctx, machine, sid, callerA, auth, "wrong-incarnation", "ckpt-1"); !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("wrong incarnation confirm err = %v, want ErrClaimChanged", err)
	}

	// 4. Candidate A confirms -> immutable ownership + audit row (actor_kind='candidate_device').
	confirmed, err := store.ConfirmSessionClaim(ctx, machine, sid, callerA, auth, cand.Incarnation, "ckpt-1")
	if err != nil {
		t.Fatalf("ConfirmSessionClaim: %v", err)
	}
	if confirmed.Subject != subjectA || confirmed.Incarnation != cand.Incarnation || confirmed.AuditID == "" {
		t.Fatalf("unexpected confirmed ownership: %+v", confirmed)
	}
	var actorKind, credID string
	var bindRev int64
	if err := rawDB.QueryRow(ctx, `SELECT actor_kind, credential_id, binding_revision FROM session_attribution_audit WHERE id=$1::uuid`, confirmed.AuditID).Scan(&actorKind, &credID, &bindRev); err != nil {
		t.Fatalf("audit row lookup: %v", err)
	}
	if actorKind != "candidate_device" || credID != "cred-a" || bindRev != 1 {
		t.Fatalf("unexpected audit metadata: actor_kind=%q cred=%q rev=%d", actorKind, credID, bindRev)
	}

	// 5. Second confirmation fails with ErrEnrollmentConflict (immutable ownership).
	if _, err := store.ConfirmSessionClaim(ctx, machine, sid, callerA, auth, cand.Incarnation, "ckpt-1"); !errors.Is(err, db.ErrEnrollmentConflict) {
		t.Fatalf("second confirm err = %v, want ErrEnrollmentConflict", err)
	}

	// 6. Forged node receipt with no matching intent writes neither ownership nor candidate.
	forgedSID := "sess-forged-" + rand.Text()
	if err := rawDB.PutNodeSession(ctx, machine, forgedSID, db.NodeSession{
		Launcher:    "claude",
		Cwd:         "/work",
		StartedAt:   time.Now().UTC(),
		CreationID:  "forged-creation",
		Incarnation: "forged-incarnation",
	}); err != nil {
		t.Fatalf("PutNodeSession forged: %v", err)
	}
	if o, _ := rawDB.SessionShareOwner(ctx, machine, forgedSID); o != nil {
		t.Fatalf("forged receipt created ownership: %+v", o)
	}
	if c, _ := store.SessionShareClaimCandidate(ctx, machine, forgedSID); c != nil {
		t.Fatalf("forged receipt created candidate: %+v", c)
	}

	// 7. Existing owned session never receives a candidate even if node_sessions updates with a claim intent.
	ownedSID := "sess-owned-" + rand.Text()
	if _, err := rawDB.AttributeSession(ctx, db.SessionShareOwnership{
		Machine: machine, SessionID: ownedSID, Issuer: issuer, Subject: subjectB, Incarnation: "inc-b", Generation: gen,
	}, "admin", "pre-owned", "ckpt-pre"); err != nil {
		t.Fatalf("AttributeSession: %v", err)
	}
	intent2, err := store.BeginSessionCreationCandidate(ctx, machine, callerA, auth)
	if err != nil {
		t.Fatalf("BeginSessionCreationCandidate 2: %v", err)
	}
	if err := rawDB.PutNodeSession(ctx, machine, ownedSID, db.NodeSession{
		Launcher: "claude", Cwd: "/work", StartedAt: time.Now().UTC(),
		CreationID: intent2.CreationID, Incarnation: intent2.Incarnation,
	}); err != nil {
		t.Fatalf("PutNodeSession owned: %v", err)
	}
	if c, _ := store.SessionShareClaimCandidate(ctx, machine, ownedSID); c != nil {
		t.Fatalf("already-owned session must not gain candidate: %+v", c)
	}

	// 8. Plan share origin round-trip.
	planID := "plan_" + rand.Text()
	if err := store.PutTaskPlanShareOrigin(ctx, planID, issuer, subjectA); err != nil {
		t.Fatalf("PutTaskPlanShareOrigin: %v", err)
	}
	orig, err := store.TaskPlanShareOrigin(ctx, planID)
	if err != nil || orig == nil || orig.Issuer != issuer || orig.OwnerSubject != subjectA {
		t.Fatalf("TaskPlanShareOrigin = %+v, %v", orig, err)
	}
}

func TestAdminSessionClaimCandidatesBatch(t *testing.T) {
	rawDB, store := openClaimsTestDB(t)
	ctx := context.Background()
	issuer := "issuer-batch-" + rand.Text()
	otherIssuer := "issuer-other-" + rand.Text()
	subA := "10000000-0000-4000-8000-000000000101"
	subB := "10000000-0000-4000-8000-000000000102"
	m1 := "m-batch-1-" + rand.Text()
	m2 := "m-batch-2-" + rand.Text()
	gen := "gen-1"

	recordCand := func(iss, machine, sid, subj string) {
		t.Helper()
		caller := devicewire.Caller{Kind: devicewire.CallerKindDevice, Issuer: iss, CredentialID: "c1", OwnerSubject: subj, BindingRevision: 1, AdmissionID: "a1"}
		auth := devicewire.ShareAuthority{Issuer: iss, Machine: machine, Generation: gen}
		intent, err := store.BeginSessionCreationCandidate(ctx, machine, caller, auth)
		if err != nil {
			t.Fatalf("BeginSessionCreationCandidate: %v", err)
		}
		if err := rawDB.PutNodeSession(ctx, machine, sid, db.NodeSession{CreationID: intent.CreationID, Incarnation: intent.Incarnation}); err != nil {
			t.Fatalf("PutNodeSession: %v", err)
		}
	}
	recordCand(issuer, m1, "s-cand-1", subA)
	recordCand(issuer, m2, "s-cand-2", subB)
	recordCand(otherIssuer, m1, "s-other-iss", subA)

	all, err := store.AdminSessionClaimCandidates(ctx, issuer, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("AdminSessionClaimCandidates(all) = %+v, err=%v; want 2", all, err)
	}
	onlyM1, err := store.AdminSessionClaimCandidates(ctx, issuer, m1)
	if err != nil || len(onlyM1) != 1 || onlyM1[0].SessionID != "s-cand-1" || onlyM1[0].CandidateSubject != subA {
		t.Fatalf("AdminSessionClaimCandidates(m1) = %+v, err=%v", onlyM1, err)
	}
	// Once confirmed, session must no longer appear in AdminSessionClaimCandidates.
	callerA := devicewire.Caller{Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: "c1", OwnerSubject: subA, BindingRevision: 1, AdmissionID: "a1"}
	auth1 := devicewire.ShareAuthority{Issuer: issuer, Machine: m1, Generation: gen}
	if _, err := store.ConfirmSessionClaim(ctx, m1, "s-cand-1", callerA, auth1, onlyM1[0].Incarnation, "ckpt-1"); err != nil {
		t.Fatalf("ConfirmSessionClaim: %v", err)
	}
	afterM1, err := store.AdminSessionClaimCandidates(ctx, issuer, m1)
	if err != nil || len(afterM1) != 0 {
		t.Fatalf("confirmed session still returned as candidate: %+v, err=%v", afterM1, err)
	}
}

func TestSingleOwnerSelfClaimAndConcurrency(t *testing.T) {
	rawDB, store := openClaimsTestDB(t)
	ctx := context.Background()
	issuer := "issuer-selfclaim-" + rand.Text()
	machine := "m-selfclaim-" + rand.Text()
	gen := "gen-" + rand.Text()

	subA, err := rawDB.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "create sole owner")
	if err != nil {
		t.Fatal(err)
	}
	credEnrolled := "dev-enrolled-" + rand.Text()
	hashEnrolled := "hash-enrolled-" + rand.Text()
	if err := rawDB.CreateDeviceToken(ctx, db.DeviceToken{ID: credEnrolled, Name: "Owner Laptop", Kind: "web", Role: "full"}, hashEnrolled); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.EnrollOwner(ctx, issuer, credEnrolled, subA.Subject, "admin-1", "enroll laptop", 0); err != nil {
		t.Fatal(err)
	}

	binding, sole, release, err := rawDB.AdmitOwnerWithSingleOwnerFence(ctx, issuer, hashEnrolled)
	if err != nil {
		t.Fatalf("AdmitOwnerWithSingleOwnerFence: %v", err)
	}
	if !sole || binding.Subject == nil || *binding.Subject != subA.Subject || binding.CredentialID != credEnrolled {
		release()
		t.Fatalf("unexpected fence result: binding=%+v sole=%v", binding, sole)
	}

	// ConfirmOwnerSelfClaim requires SingleOwnerSelfClaim=true.
	auth := devicewire.ShareAuthority{Issuer: issuer, Machine: machine, Generation: gen}
	sid := "sess-cli-" + rand.Text()
	callerNoFlag := devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: devicewire.CredentialID(credEnrolled),
		OwnerSubject: subA.Subject, BindingRevision: binding.Revision, AdmissionID: "adm-1",
	}
	if _, err := store.ConfirmOwnerSelfClaim(ctx, machine, sid, callerNoFlag, auth, "inc-1", "ckpt-1"); !errors.Is(err, db.ErrOwnerAdmission) {
		release()
		t.Fatalf("ConfirmOwnerSelfClaim without flag = %v, want ErrOwnerAdmission", err)
	}

	// ConfirmOwnerSelfClaim with SingleOwnerSelfClaim=true commits immutable ownership + owner_self_claim audit.
	caller := callerNoFlag
	caller.SingleOwnerSelfClaim = true
	owned, err := store.ConfirmOwnerSelfClaim(ctx, machine, sid, caller, auth, "inc-1", "ckpt-1")
	if err != nil {
		release()
		t.Fatalf("ConfirmOwnerSelfClaim: %v", err)
	}
	if owned.Subject != subA.Subject || owned.Incarnation != "inc-1" || owned.AuditID == "" || owned.Revision != 1 {
		release()
		t.Fatalf("unexpected ownership: %+v", owned)
	}

	// Immutable once confirmed: a second ConfirmOwnerSelfClaim conflicts.
	if _, err := store.ConfirmOwnerSelfClaim(ctx, machine, sid, caller, auth, "inc-1", "ckpt-1"); !errors.Is(err, db.ErrEnrollmentConflict) {
		release()
		t.Fatalf("second ConfirmOwnerSelfClaim = %v, want ErrEnrollmentConflict", err)
	}

	// Verify audit row and AdminSessionOwnerships / AdminSessionAttributionAudits provenance.
	var actorKind, auditCred, auditReason string
	var bindRev int64
	if err := rawDB.QueryRow(ctx, `SELECT actor_kind, credential_id, binding_revision, reason FROM session_attribution_audit WHERE id=$1::uuid`, owned.AuditID).
		Scan(&actorKind, &auditCred, &bindRev, &auditReason); err != nil {
		release()
		t.Fatal(err)
	}
	if actorKind != AttributionActorOwnerSelfClaim || auditCred != credEnrolled || bindRev != binding.Revision || auditReason != AttributionReasonOwnerSelfClaimed {
		release()
		t.Fatalf("unexpected audit row: actor=%q cred=%q rev=%d reason=%q", actorKind, auditCred, bindRev, auditReason)
	}
	adminOwn, err := rawDB.AdminSessionOwnerships(ctx, issuer, machine)
	if err != nil || len(adminOwn) != 1 || adminOwn[0].AttributionActorKind != AttributionActorOwnerSelfClaim || adminOwn[0].AttributionCredentialID != credEnrolled {
		release()
		t.Fatalf("AdminSessionOwnerships = %+v, err=%v", adminOwn, err)
	}
	audits, err := store.AdminSessionAttributionAudits(ctx, issuer, machine)
	if err != nil || len(audits) != 1 || audits[0].ActorKind != AttributionActorOwnerSelfClaim || audits[0].CredentialID != credEnrolled {
		release()
		t.Fatalf("AdminSessionAttributionAudits = %+v, err=%v", audits, err)
	}
	release()

	// Session with a pending candidate refuses ConfirmOwnerSelfClaim with ErrClaimChanged.
	sidCand := "sess-cand-" + rand.Text()
	intent, err := store.BeginSessionCreationCandidate(ctx, machine, callerNoFlag, auth)
	if err != nil {
		t.Fatal(err)
	}
	if err := rawDB.PutNodeSession(ctx, machine, sidCand, db.NodeSession{
		Launcher: "claude", Cwd: "/work", StartedAt: time.Now().UTC(),
		CreationID: intent.CreationID, Incarnation: intent.Incarnation,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfirmOwnerSelfClaim(ctx, machine, sidCand, caller, auth, intent.Incarnation, "ckpt-c"); !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("ConfirmOwnerSelfClaim with candidate = %v, want ErrClaimChanged", err)
	}

	// Concurrent ConfirmOwnerSelfClaim race on the same unattributed session: exactly 1 succeeds.
	sidRace := "sess-race-" + rand.Text()
	var wg sync.WaitGroup
	var wins, conflicts int
	var mu sync.Mutex
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, cerr := store.ConfirmOwnerSelfClaim(ctx, machine, sidRace, caller, auth, fmt.Sprintf("inc-%d", idx), fmt.Sprintf("ckpt-%d", idx))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case cerr == nil:
				wins++
			case errors.Is(cerr, db.ErrEnrollmentConflict):
				conflicts++
			default:
				t.Errorf("unexpected race error: %v", cerr)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || conflicts != 5 {
		t.Fatalf("ConfirmOwnerSelfClaim race: wins=%d conflicts=%d, want 1 and 5", wins, conflicts)
	}
}
