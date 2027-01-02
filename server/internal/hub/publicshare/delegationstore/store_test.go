package delegationstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openTestDB(t *testing.T) (*db.DB, *Store) {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d, NewFromDB(d)
}

func hashTestToken(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

type delegationStoreProvider struct{ s *Store }

func (p delegationStoreProvider) ShareDelegationStoreHandle() *Store { return p.s }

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

type customDelegationFake struct {
	called bool
}

func (c *customDelegationFake) RevokeShareDelegationTurn(_ context.Context, _ string) error {
	c.called = true
	return nil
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
	if got := StoreOf(delegationStoreProvider{s: s}); got != s {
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
	type revoker interface {
		RevokeShareDelegationTurn(context.Context, string) error
	}
	if got, ok := Resolve[revoker](nil); ok || got != nil {
		t.Fatalf("Resolve(nil) = (%v, %v), want (nil, false)", got, ok)
	}
	var nilFake *customDelegationFake
	if got, ok := Resolve[revoker](nilFake); ok || got != nil {
		t.Fatalf("Resolve((*customDelegationFake)(nil)) = (%v, %v), want (nil, false)", got, ok)
	}
	var nilDB *db.DB
	if got, ok := Resolve[revoker](nilDB); ok || got != nil {
		t.Fatalf("Resolve((*db.DB)(nil)) = (%v, %v), want (nil, false)", got, ok)
	}
	cyclic := &cyclicEmbeddedWrapper{}
	cyclic.cyclicEmbeddedWrapper = cyclic
	if got, ok := Resolve[revoker](cyclic); ok || got != nil {
		t.Fatalf("Resolve(cyclic) = (%v, %v), want (nil, false)", got, ok)
	}
	if got, ok := Resolve[revoker]("unrelated"); ok || got != nil {
		t.Fatalf("Resolve(string) = (%v, %v), want (nil, false)", got, ok)
	}

	fake := &customDelegationFake{}
	gotFake, ok := Resolve[revoker](fake)
	if !ok || gotFake != fake {
		t.Fatalf("Resolve(customFake) = (%v, %v), want (%v, true)", gotFake, ok, fake)
	}
	if err := gotFake.RevokeShareDelegationTurn(t.Context(), "tok"); err != nil || !fake.called {
		t.Fatalf("customFake call failed: err=%v called=%v", err, fake.called)
	}

	s := NewFromDB(&db.DB{})
	if got, ok := Resolve[revoker](delegationStoreProvider{s: s}); !ok || got != s {
		t.Fatalf("Resolve(provider) = (%v, %v), want (%p, true)", got, ok, s)
	}
	if got, ok := Resolve[revoker](&db.DB{}); !ok || got == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want non-nil true", got, ok)
	}
	if got, ok := Resolve[revoker](&dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}}); !ok || got == nil {
		t.Fatalf("Resolve(dbOverrideLikeWrapper) = (%v, %v), want non-nil true", got, ok)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := t.Context()
	var nilExec *typedNilExecutor
	var nilHandle *db.SQLHandle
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
			if err := tc.store.PutShareDelegationTurn(ctx, "tok", ShareDelegationTurn{
				ManagerID: "assistant", ConversationMachine: "m1", ConversationSession: "s1", ClientMsgID: "c1",
				Issuer: "iss", CredentialID: "cred", OwnerSubject: "sub", BindingRevision: 1, AdmissionID: "adm",
				ExpiresAt: time.Now().UTC().Add(time.Minute),
			}); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("PutShareDelegationTurn err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.RevokeShareDelegationTurn(ctx, "tok"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("RevokeShareDelegationTurn err = %v, want ErrNilExecutor", err)
			}
			if _, ok, err := tc.store.VerifyShareDelegationTurn(ctx, "tok", "assistant", "m1", "s1", "c1", "iss"); ok || !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("VerifyShareDelegationTurn = (ok=%v, err=%v), want (false, ErrNilExecutor)", ok, err)
			}
			if err := tc.store.PutSharePlanStartGrants(ctx, nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("PutSharePlanStartGrants err = %v, want ErrNilExecutor", err)
			}
			if _, ok, err := tc.store.ConsumeSharePlanStartGrant(ctx, "tok", "assistant", "plan-1", 0, "todo_1", "iss", "m1"); ok || !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ConsumeSharePlanStartGrant = (ok=%v, err=%v), want (false, ErrNilExecutor)", ok, err)
			}
		})
	}
}

func TestShareDelegationTurnReplayExpiryRevocation(t *testing.T) {
	ctx := context.Background()
	rawDB, store := openTestDB(t)

	issuer := "issuer-" + rand.Text()
	subj, err := rawDB.CreateOwnerSubject(ctx, issuer, "Owner A", "admin", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject: %v", err)
	}
	credID := "dev-" + rand.Text()
	devRaw := "tok-" + rand.Text()
	if err := rawDB.CreateDeviceToken(ctx, db.DeviceToken{ID: credID, Name: "Laptop", Role: "full", Kind: "web"}, hashTestToken(devRaw)); err != nil {
		t.Fatalf("CreateDeviceToken: %v", err)
	}
	binding, err := rawDB.EnrollOwner(ctx, issuer, credID, subj.Subject, "admin", "enroll", 0)
	if err != nil {
		t.Fatalf("EnrollOwner: %v", err)
	}

	// 1. Happy path up to max_claims=2, then 3rd call rejected (replay limit).
	rawTok := rand.Text() + rand.Text()
	if err := store.PutShareDelegationTurn(ctx, rawTok, ShareDelegationTurn{
		ManagerID:           "assistant",
		ConversationMachine: "m1",
		ConversationSession: "conv-1",
		ClientMsgID:         "msg-1",
		Issuer:              issuer,
		CredentialID:        credID,
		OwnerSubject:        subj.Subject,
		BindingRevision:     binding.Revision,
		AdmissionID:         "adm-1",
		MaxClaims:           2,
		ExpiresAt:           time.Now().UTC().Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("PutShareDelegationTurn: %v", err)
	}
	for i := range 2 {
		id, ok, err := store.VerifyShareDelegationTurn(ctx, rawTok, "assistant", "m1", "conv-1", "msg-1", issuer)
		if err != nil || !ok || id.OwnerSubject != subj.Subject || id.CredentialID != credID {
			t.Fatalf("verify #%d: ok=%v id=%+v err=%v", i+1, ok, id, err)
		}
	}
	if _, ok, err := store.VerifyShareDelegationTurn(ctx, rawTok, "assistant", "m1", "conv-1", "msg-1", issuer); err != nil || ok {
		t.Fatalf("3rd verify past max_claims should fail: ok=%v err=%v", ok, err)
	}

	// 2. Wrong manager / conversation / client_msg_id rejected.
	rawTok2 := rand.Text() + rand.Text()
	if err := store.PutShareDelegationTurn(ctx, rawTok2, ShareDelegationTurn{
		ManagerID: "assistant", ConversationMachine: "m1", ConversationSession: "conv-2", ClientMsgID: "msg-2",
		Issuer: issuer, CredentialID: credID, OwnerSubject: subj.Subject, BindingRevision: binding.Revision,
		AdmissionID: "adm-2", MaxClaims: 16, ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("PutShareDelegationTurn 2: %v", err)
	}
	if _, ok, _ := store.VerifyShareDelegationTurn(ctx, rawTok2, "other-mgr", "m1", "conv-2", "msg-2", issuer); ok {
		t.Fatal("wrong manager accepted")
	}
	if _, ok, _ := store.VerifyShareDelegationTurn(ctx, rawTok2, "assistant", "m1", "conv-other", "msg-2", issuer); ok {
		t.Fatal("wrong conversation accepted")
	}
	if _, ok, _ := store.VerifyShareDelegationTurn(ctx, rawTok2, "assistant", "m1", "conv-2", "msg-other", issuer); ok {
		t.Fatal("wrong client_msg_id accepted")
	}

	// 3. Revoked token rejected.
	if err := store.RevokeShareDelegationTurn(ctx, rawTok2); err != nil {
		t.Fatalf("RevokeShareDelegationTurn: %v", err)
	}
	if _, ok, _ := store.VerifyShareDelegationTurn(ctx, rawTok2, "assistant", "m1", "conv-2", "msg-2", issuer); ok {
		t.Fatal("revoked turn token accepted")
	}

	// 4. Expired token rejected.
	rawExpired := rand.Text() + rand.Text()
	if err := store.PutShareDelegationTurn(ctx, rawExpired, ShareDelegationTurn{
		ManagerID: "assistant", ConversationMachine: "m1", ConversationSession: "conv-3", ClientMsgID: "msg-3",
		Issuer: issuer, CredentialID: credID, OwnerSubject: subj.Subject, BindingRevision: binding.Revision,
		AdmissionID: "adm-3", MaxClaims: 16, ExpiresAt: time.Now().UTC().Add(-time.Minute),
	}); err != nil {
		t.Fatalf("PutShareDelegationTurn expired: %v", err)
	}
	if _, ok, _ := store.VerifyShareDelegationTurn(ctx, rawExpired, "assistant", "m1", "conv-3", "msg-3", issuer); ok {
		t.Fatal("expired turn token accepted")
	}

	// 5. Device revocation invalidates live turn token immediately.
	rawTokLive := rand.Text() + rand.Text()
	if err := store.PutShareDelegationTurn(ctx, rawTokLive, ShareDelegationTurn{
		ManagerID: "assistant", ConversationMachine: "m1", ConversationSession: "conv-4", ClientMsgID: "msg-4",
		Issuer: issuer, CredentialID: credID, OwnerSubject: subj.Subject, BindingRevision: binding.Revision,
		AdmissionID: "adm-4", MaxClaims: 16, ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("PutShareDelegationTurn live: %v", err)
	}
	if _, err := rawDB.WithdrawOwner(ctx, issuer, credID, "admin", "compromised", binding.Revision); err != nil {
		t.Fatalf("WithdrawOwner: %v", err)
	}
	if _, ok, _ := store.VerifyShareDelegationTurn(ctx, rawTokLive, "assistant", "m1", "conv-4", "msg-4", issuer); ok {
		t.Fatal("turn token accepted after device revocation")
	}
}

func TestSharePlanStartGrantOneTimeExpiryAndRevocation(t *testing.T) {
	rawDB, store := openTestDB(t)
	ctx := context.Background()
	issuer := "hub-plan-" + rand.Text()

	subj, err := rawDB.CreateOwnerSubject(ctx, issuer, "Owner A", "admin", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject: %v", err)
	}
	credID := "dev-" + rand.Text()
	devRaw := "tok-" + rand.Text()
	if err := rawDB.CreateDeviceToken(ctx, db.DeviceToken{
		ID: credID, Name: "Phone", Role: "full", Kind: "web",
	}, hashTestToken(devRaw)); err != nil {
		t.Fatalf("CreateDeviceToken: %v", err)
	}
	binding, err := rawDB.EnrollOwner(ctx, issuer, credID, subj.Subject, "admin", "enroll", 0)
	if err != nil {
		t.Fatalf("EnrollOwner: %v", err)
	}

	// 1. One-time grant bound to (manager, plan, task_index, todo): succeeds once, replay fails.
	tok0 := rand.Text() + rand.Text()
	tok1 := rand.Text() + rand.Text()
	err = store.PutSharePlanStartGrants(ctx, []SharePlanStartGrant{
		{
			RawToken: tok0, ManagerID: "assistant", PlanID: "plan-1", TaskIndex: 0, TodoID: "todo_a",
			Issuer: issuer, CredentialID: credID, OwnerSubject: subj.Subject, BindingRevision: binding.Revision,
			AdmissionID: "adm-p1", ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
		},
		{
			RawToken: tok1, ManagerID: "assistant", PlanID: "plan-1", TaskIndex: 1, TodoID: "todo_b",
			Issuer: issuer, CredentialID: credID, OwnerSubject: subj.Subject, BindingRevision: binding.Revision,
			AdmissionID: "adm-p1", ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
		},
	})
	if err != nil {
		t.Fatalf("PutSharePlanStartGrants: %v", err)
	}
	// Duplicate (manager, plan, task_index, todo) must fail UNIQUE constraint.
	if dupErr := store.PutSharePlanStartGrants(ctx, []SharePlanStartGrant{{
		RawToken: rand.Text() + rand.Text(), ManagerID: "assistant", PlanID: "plan-1", TaskIndex: 0, TodoID: "todo_a",
		Issuer: issuer, CredentialID: credID, OwnerSubject: subj.Subject, BindingRevision: binding.Revision,
		AdmissionID: "adm-dup", ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
	}}); dupErr == nil {
		t.Fatal("duplicate grant for same plan item succeeded; expected UNIQUE violation")
	}

	// Wrong manager / plan / index / todo / issuer must fail without consuming.
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok0, "other-mgr", "plan-1", 0, "todo_a", issuer, "m1"); err != nil || ok {
		t.Fatalf("wrong manager accepted: ok=%v err=%v", ok, err)
	}
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok0, "assistant", "plan-other", 0, "todo_a", issuer, "m1"); err != nil || ok {
		t.Fatalf("wrong plan accepted: ok=%v err=%v", ok, err)
	}
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok0, "assistant", "plan-1", 1, "todo_a", issuer, "m1"); err != nil || ok {
		t.Fatalf("wrong task_index accepted: ok=%v err=%v", ok, err)
	}
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok0, "assistant", "plan-1", 0, "todo_b", issuer, "m1"); err != nil || ok {
		t.Fatalf("wrong todo_id accepted: ok=%v err=%v", ok, err)
	}
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok0, "assistant", "plan-1", 0, "todo_a", "other-issuer", "m1"); err != nil || ok {
		t.Fatalf("wrong issuer accepted: ok=%v err=%v", ok, err)
	}

	// Exact match succeeds once.
	ident, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok0, "assistant", "plan-1", 0, "todo_a", issuer, "m1")
	if err != nil || !ok || ident.OwnerSubject != subj.Subject || ident.CredentialID != credID || ident.BindingRevision != binding.Revision {
		t.Fatalf("ConsumeSharePlanStartGrant #1: ok=%v ident=%+v err=%v", ok, ident, err)
	}
	// Replay of same plan item token fails immediately.
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok0, "assistant", "plan-1", 0, "todo_a", issuer, "m1"); err != nil || ok {
		t.Fatalf("replay of consumed grant succeeded: ok=%v err=%v", ok, err)
	}

	// 2. Expired grant rejected.
	tokExp := rand.Text() + rand.Text()
	if err := store.PutSharePlanStartGrants(ctx, []SharePlanStartGrant{{
		RawToken: tokExp, ManagerID: "assistant", PlanID: "plan-exp", TaskIndex: 0, TodoID: "todo_exp",
		Issuer: issuer, CredentialID: credID, OwnerSubject: subj.Subject, BindingRevision: binding.Revision,
		AdmissionID: "adm-exp", ExpiresAt: time.Now().UTC().Add(-time.Second),
	}}); err != nil {
		t.Fatalf("PutSharePlanStartGrants expired: %v", err)
	}
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tokExp, "assistant", "plan-exp", 0, "todo_exp", issuer, "m1"); err != nil || ok {
		t.Fatalf("expired grant accepted: ok=%v err=%v", ok, err)
	}

	// 3. Live revocation between Start click and dispatch rejects grant immediately.
	if _, err := rawDB.WithdrawOwner(ctx, issuer, credID, "admin", "lost device", binding.Revision); err != nil {
		t.Fatalf("WithdrawOwner: %v", err)
	}
	if _, ok, err := store.ConsumeSharePlanStartGrant(ctx, tok1, "assistant", "plan-1", 1, "todo_b", issuer, "m1"); err != nil || ok {
		t.Fatalf("grant accepted after device revocation: ok=%v err=%v", ok, err)
	}
}
