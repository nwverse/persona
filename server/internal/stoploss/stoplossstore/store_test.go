package stoplossstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openDBAndStore(t testing.TB) (*db.DB, *Store) {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return d, NewFromDB(d)
}

type stopLossStoreProvider struct{ s *Store }

func (p stopLossStoreProvider) StopLossStoreHandle() *Store { return p.s }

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

type customStopLossStore struct {
	called bool
}

func (c *customStopLossStore) ActivateStopLossDirective(_ context.Context, req proto.StopLossDirective, _ int64) (proto.StopLossDirective, error) {
	c.called = true
	return req, nil
}

func (c *customStopLossStore) ClearStopLossDirective(_ context.Context, _ proto.StopLossDirectiveID, _ string) (proto.StopLossDirective, bool, error) {
	c.called = true
	return proto.StopLossDirective{}, false, nil
}

func (c *customStopLossStore) ActiveStopLossSnapshot(_ context.Context) (proto.StopLossSnapshot, error) {
	c.called = true
	return proto.StopLossSnapshot{Revision: 42}, nil
}

func (c *customStopLossStore) ListStopLossDirectives(_ context.Context, _ bool, _ int) ([]proto.StopLossDirective, int64, error) {
	c.called = true
	return nil, 42, nil
}

func (c *customStopLossStore) ExpireStopLossDirectives(_ context.Context) (int64, error) {
	c.called = true
	return 0, nil
}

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
	var nilWrapper *embeddedDBWrapper
	if got := StoreOf(nilWrapper); got != nil {
		t.Fatalf("StoreOf((*embeddedDBWrapper)(nil)) = %v, want nil", got)
	}
	var nilNested *nestedEmbeddedDBWrapper
	if got := StoreOf(nilNested); got != nil {
		t.Fatalf("StoreOf((*nestedEmbeddedDBWrapper)(nil)) = %v, want nil", got)
	}
	if got := StoreOf(&embeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&embeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{}}); got != nil {
		t.Fatalf("StoreOf(&nestedEmbeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}
	cyc := &cyclicEmbeddedWrapper{}
	cyc.cyclicEmbeddedWrapper = cyc
	if got := StoreOf(cyc); got != nil {
		t.Fatalf("StoreOf(cyclic) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(stopLossStoreProvider{s: s}); got != s {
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
		t.Fatal("StoreOf(&nestedEmbeddedDBWrapper{...}) = nil, want non-nil adapted *Store")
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
}

func TestResolve(t *testing.T) {
	if _, ok := Resolve[stoploss.Store](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[stoploss.Store]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[stoploss.Store]((*db.SQLHandle)(nil)); ok {
		t.Fatal("Resolve((*db.SQLHandle)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[stoploss.Store]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[stoploss.Store]((*customStopLossStore)(nil)); ok {
		t.Fatal("Resolve((*customStopLossStore)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[stoploss.Store]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}

	custom := &customStopLossStore{}
	gotCustom, ok := Resolve[stoploss.Store](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	snap, err := gotCustom.ActiveStopLossSnapshot(t.Context())
	if err != nil || !custom.called || snap.Revision != 42 {
		t.Fatalf("custom ActiveStopLossSnapshot = (%+v, %v) called=%v", snap, err, custom.called)
	}

	s := New(db.NewExecutor(&db.DB{}))
	gotProvider, ok := Resolve[stoploss.Store](stopLossStoreProvider{s: s})
	if !ok || gotProvider != s {
		t.Fatalf("Resolve(provider) = (%v, %v), want (%p, true)", gotProvider, ok, s)
	}

	gotDB, ok := Resolve[stoploss.Store](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.ActiveStopLossSnapshot(t.Context()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB ActiveStopLossSnapshot err = %v, want db.ErrNilExecutor", err)
	}

	gotEmbedded, ok := Resolve[stoploss.Store](dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}})
	if !ok || gotEmbedded == nil {
		t.Fatalf("Resolve(dbOverrideLikeWrapper) = (%v, %v), want adapted *Store", gotEmbedded, ok)
	}
	if _, err := gotEmbedded.ActiveStopLossSnapshot(t.Context()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted dbOverrideLikeWrapper ActiveStopLossSnapshot err = %v, want db.ErrNilExecutor", err)
	}

	gotNested, ok := Resolve[stoploss.Store](&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}})
	if !ok || gotNested == nil {
		t.Fatalf("Resolve(nestedEmbeddedDBWrapper) = (%v, %v), want adapted *Store", gotNested, ok)
	}
	if _, err := gotNested.ActiveStopLossSnapshot(t.Context()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted nestedEmbeddedDBWrapper ActiveStopLossSnapshot err = %v, want db.ErrNilExecutor", err)
	}

	gotHandle, ok := Resolve[stoploss.Store](db.NewExecutor(&db.DB{}))
	if !ok || gotHandle == nil {
		t.Fatalf("Resolve(db.SQLHandle) = (%v, %v), want adapted *Store", gotHandle, ok)
	}
	if _, err := gotHandle.ActiveStopLossSnapshot(t.Context()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached SQLHandle ActiveStopLossSnapshot err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := t.Context()
	req := proto.StopLossDirective{
		ID:        "sl-nil",
		Scope:     proto.StopLossScopeMachine,
		Target:    "box-nil",
		Action:    proto.StopLossActionDrain,
		Reason:    "fail closed",
		CreatedBy: "owner",
	}
	var (
		nilStore  *Store
		nilDB     *db.DB
		nilHandle *db.SQLHandle
	)
	cases := []struct {
		name  string
		store *Store
	}{
		{name: "nil store", store: nilStore},
		{name: "zero store", store: &Store{}},
		{name: "nil executor", store: New(nil)},
		{name: "typed nil SQLHandle", store: New(nilHandle)},
		{name: "zero SQLHandle", store: New(db.SQLHandle{})},
		{name: "nil DB", store: NewFromDB(nilDB)},
		{name: "detached DB", store: NewFromDB(&db.DB{})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.store.ActivateStopLossDirective(ctx, req, 0); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ActivateStopLossDirective err = %v, want db.ErrNilExecutor", err)
			}
			if _, _, err := tc.store.ClearStopLossDirective(ctx, req.ID, "owner"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ClearStopLossDirective err = %v, want db.ErrNilExecutor", err)
			}
			if _, _, err := tc.store.ClearStopLossDirective(ctx, "", "owner"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ClearStopLossDirective(empty id) err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.ExpireStopLossDirectives(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ExpireStopLossDirectives err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.ActiveStopLossSnapshot(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ActiveStopLossSnapshot err = %v, want db.ErrNilExecutor", err)
			}
			if _, _, err := tc.store.ListStopLossDirectives(ctx, true, 50); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ListStopLossDirectives err = %v, want db.ErrNilExecutor", err)
			}
		})
	}
}

func TestStopLossDirectivesPersistenceRestartMonotonicRevisionAndExpiry(t *testing.T) {
	d, st := openDBAndStore(t)
	ctx := context.Background()

	// Controller 1 activates a durable drain directive and a short-lived cancel directive.
	ctrl1 := stoploss.NewController(st)
	dDrain, snap1, err := ctrl1.Activate(ctx, proto.StopLossDirective{
		ID:        "sl-persist-1",
		Scope:     proto.StopLossScopeWorkflow,
		Target:    "todo:wf-1",
		Action:    proto.StopLossActionDrain,
		Reason:    "operator drain",
		CreatedBy: "owner",
	}, 0)
	if err != nil {
		t.Fatalf("activate drain: %v", err)
	}
	if dDrain.Revision <= 0 || snap1.Revision != dDrain.Revision || len(snap1.Directives) != 1 {
		t.Fatalf("unexpected drain result: d=%+v snap=%+v", dDrain, snap1)
	}

	// Simulate Manager restart: brand-new Controller hydrates from Postgres and enforces immediately.
	ctrl2 := stoploss.NewController(st)
	hydrated, err := ctrl2.Hydrate(ctx)
	if err != nil {
		t.Fatalf("hydrate after restart: %v", err)
	}
	if hydrated.Revision != dDrain.Revision || len(hydrated.Directives) != 1 || hydrated.Directives[0].ID != "sl-persist-1" {
		t.Fatalf("hydrated snapshot mismatch: %+v", hydrated)
	}
	if err := ctrl2.CheckNewStart(stoploss.NewTarget().WithWorkflow("todo:wf-1")); !stoploss.IsBlocked(err) {
		t.Fatalf("expected hydrated controller to block workflow start, got %v", err)
	}

	// Clear must monotonically advance revision in Postgres and remove from active snapshot.
	cleared, snapClear, found, err := ctrl2.Clear(ctx, "sl-persist-1", "owner")
	if err != nil || !found {
		t.Fatalf("clear directive: found=%v err=%v", found, err)
	}
	if cleared.State != proto.StopLossStateCleared || cleared.Revision <= dDrain.Revision || snapClear.Revision != cleared.Revision {
		t.Fatalf("clear revision must advance: activate=%d clear=%d snap=%d state=%s",
			dDrain.Revision, cleared.Revision, snapClear.Revision, cleared.State)
	}
	if len(snapClear.Directives) != 0 {
		t.Fatalf("active snapshot after clear must be empty, got %+v", snapClear.Directives)
	}
	all, listRev, err := ctrl2.List(ctx, true, 50)
	if err != nil || listRev != cleared.Revision || len(all) != 1 || all[0].State != proto.StopLossStateCleared {
		t.Fatalf("List(includeAll=true): items=%+v rev=%d err=%v", all, listRev, err)
	}

	// Re-activate same ID -> revision strictly advances again.
	reactivated, _, err := ctrl2.Activate(ctx, proto.StopLossDirective{
		ID:        "sl-persist-1",
		Scope:     proto.StopLossScopeWorkflow,
		Target:    "todo:wf-1",
		Action:    proto.StopLossActionCancel,
		Reason:    "escalated to cancel",
		CreatedBy: "owner",
	}, 0)
	if err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	if reactivated.Revision <= cleared.Revision || reactivated.Action != proto.StopLossActionCancel {
		t.Fatalf("reactivate must advance revision: cleared=%d reactivated=%+v", cleared.Revision, reactivated)
	}
	if _, _, _, err := ctrl2.Clear(ctx, "sl-persist-1", "owner"); err != nil {
		t.Fatalf("cleanup clear: %v", err)
	}

	// TTL expiry uses PostgreSQL clock_timestamp() (not transaction-frozen now()).
	dExp, _, err := ctrl2.Activate(ctx, proto.StopLossDirective{
		ID:        "sl-ttl-exp",
		Scope:     proto.StopLossScopeMachine,
		Target:    "box-ttl",
		Action:    proto.StopLossActionCancel,
		Reason:    "short ttl",
		CreatedBy: "owner",
	}, 150*time.Millisecond)
	if err != nil {
		t.Fatalf("activate ttl directive: %v", err)
	}
	if dExp.ExpiresAt.IsZero() {
		t.Fatalf("expected non-zero ExpiresAt from PG clock_timestamp(): %+v", dExp)
	}
	timer := time.NewTimer(260 * time.Millisecond)
	defer timer.Stop()
	<-timer.C

	// ActiveStopLossSnapshot filters expired rows immediately via clock_timestamp().
	snapAfterTTL, err := st.ActiveStopLossSnapshot(ctx)
	if err != nil {
		t.Fatalf("ActiveStopLossSnapshot after TTL: %v", err)
	}
	for _, item := range snapAfterTTL.Directives {
		if item.ID == "sl-ttl-exp" {
			t.Fatalf("expired directive leaked into active snapshot: %+v", item)
		}
	}

	// ExpireStopLossDirectives transitions expired rows to 'expired' with monotonic revision.
	expiredCount, err := st.ExpireStopLossDirectives(ctx)
	if err != nil {
		t.Fatalf("ExpireStopLossDirectives: %v", err)
	}
	if expiredCount != 1 {
		t.Fatalf("expiredCount = %d, want 1", expiredCount)
	}
	rows, revAfterExp, err := st.ListStopLossDirectives(ctx, true, 50)
	if err != nil {
		t.Fatalf("ListStopLossDirectives after expire: %v", err)
	}
	if revAfterExp <= dExp.Revision {
		t.Fatalf("expiry must advance revision: before=%d after=%d", dExp.Revision, revAfterExp)
	}
	foundExp := false
	for _, r := range rows {
		if r.ID == "sl-ttl-exp" {
			foundExp = true
			if r.State != proto.StopLossStateExpired {
				t.Fatalf("expected state expired, got %s", r.State)
			}
		}
	}
	if !foundExp {
		t.Fatalf("sl-ttl-exp missing from full directive list: %+v", rows)
	}

	// Writer-lease fencing rejects writes when manager holds a superseded lease epoch.
	leaseA, err := d.AcquireManagerWriterLease(ctx, "stoploss-a", 10*time.Second)
	if err != nil || leaseA == nil {
		t.Fatalf("AcquireManagerWriterLease: %+v err=%v", leaseA, err)
	}
	leaseB, err := d.TakeoverManagerWriterLease(ctx, "stoploss-b", 10*time.Second)
	if err != nil || leaseB == nil {
		t.Fatalf("TakeoverManagerWriterLease: %+v err=%v", leaseB, err)
	}
	d.SetWriterLease(leaseA)
	t.Cleanup(func() { d.SetWriterLease(nil) })
	if _, err := st.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: "sl-fenced", Scope: proto.StopLossScopeMachine, Target: "box-x", Action: proto.StopLossActionDrain,
	}, 0); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("expected ErrWriterLeaseLost under stale writer lease, got %v", err)
	}
}

func TestStopLossDirectivesConcurrentNoTornSnapshotsIdempotentClearAndNoIDTruncation(t *testing.T) {
	_, st := openDBAndStore(t)
	ctx := context.Background()

	// 1. Clearing an already-cleared or already-expired row must preserve audit history and NOT bump revision.
	d1, err := st.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: "sl-idem-1", Scope: proto.StopLossScopeMachine, Target: "box-idem", Action: proto.StopLossActionDrain, CreatedBy: "owner",
	}, 0)
	if err != nil {
		t.Fatalf("activate sl-idem-1: %v", err)
	}
	c1, found, err := st.ClearStopLossDirective(ctx, d1.ID, "alice")
	if err != nil || !found || c1.State != proto.StopLossStateCleared || c1.ClearedBy != "alice" || c1.Revision <= d1.Revision {
		t.Fatalf("first clear: c=%+v found=%v err=%v", c1, found, err)
	}
	c2, found2, err := st.ClearStopLossDirective(ctx, d1.ID, "bob")
	if err != nil || !found2 || c2.State != proto.StopLossStateCleared || c2.ClearedBy != "alice" || c2.Revision != c1.Revision || !c2.ClearedAt.Equal(c1.ClearedAt) {
		t.Fatalf("second clear mutated cleared row: first=%+v second=%+v err=%v", c1, c2, err)
	}
	// Already-expired row must NOT be overwritten to cleared.
	dExp, err := st.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: "sl-idem-exp", Scope: proto.StopLossScopeMachine, Target: "box-exp", Action: proto.StopLossActionDrain, CreatedBy: "owner",
	}, 100)
	if err != nil {
		t.Fatalf("activate sl-idem-exp: %v", err)
	}
	waitExp := time.NewTimer(180 * time.Millisecond)
	<-waitExp.C
	cExp, foundExp, err := st.ClearStopLossDirective(ctx, dExp.ID, "carol")
	if err != nil || !foundExp || cExp.State != proto.StopLossStateExpired || cExp.Revision != dExp.Revision || cExp.ClearedBy != "" {
		t.Fatalf("clearing expired row must preserve expired state & revision: got=%+v found=%v err=%v", cExp, foundExp, err)
	}

	// 2. Overlong >128-rune ID must NEVER truncate into an existing 128-char directive ID.
	exact128 := proto.StopLossDirectiveID(strings.Repeat("x", 128))
	if _, err := st.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: exact128, Scope: proto.StopLossScopeMachine, Target: "box-128", Action: proto.StopLossActionDrain, CreatedBy: "owner",
	}, 0); err != nil {
		t.Fatalf("activate 128-char id: %v", err)
	}
	if _, foundLong, err := st.ClearStopLossDirective(ctx, proto.StopLossDirectiveID(string(exact128)+"-extra"), "owner"); err != nil || foundLong {
		t.Fatalf("overlong id must return found=false without truncating: found=%v err=%v", foundLong, err)
	}
	snap128, err := st.ActiveStopLossSnapshot(ctx)
	if err != nil {
		t.Fatalf("ActiveStopLossSnapshot: %v", err)
	}
	stillActive := false
	for _, item := range snap128.Directives {
		if item.ID == exact128 {
			stillActive = true
		}
	}
	if !stillActive {
		t.Fatal("overlong ClearStopLossDirective truncated and cleared the 128-char directive!")
	}
	_, _, _ = st.ClearStopLossDirective(ctx, exact128, "owner")

	// 3. Concurrent Activate/Clear + ActiveStopLossSnapshot: advisory xact lock + REPEATABLE READ
	//    must guarantee every snapshot's revision >= every directive inside it, and final state never loses an active directive.
	const workers = 6
	var wg sync.WaitGroup
	errCh := make(chan error, workers*4)
	for w := range workers {
		wg.Go(func() {
			id := proto.StopLossDirectiveID(fmt.Sprintf("sl-conc-%d", w))
			for iter := range 4 {
				act, err := st.ActivateStopLossDirective(ctx, proto.StopLossDirective{
					ID: id, Scope: proto.StopLossScopeMachine, Target: fmt.Sprintf("box-%d", w),
					Action: proto.StopLossActionDrain, Reason: fmt.Sprintf("iter-%d", iter), CreatedBy: "owner",
				}, 0)
				if err != nil {
					errCh <- err
					return
				}
				snap, err := st.ActiveStopLossSnapshot(ctx)
				if err != nil {
					errCh <- err
					return
				}
				for _, item := range snap.Directives {
					if item.Revision > snap.Revision {
						errCh <- fmt.Errorf("torn snapshot: item.Revision=%d > snap.Revision=%d", item.Revision, snap.Revision)
						return
					}
				}
				if iter < 3 {
					if _, _, err := st.ClearStopLossDirective(ctx, act.ID, "owner"); err != nil {
						errCh <- err
						return
					}
				}
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	finalSnap, err := st.ActiveStopLossSnapshot(ctx)
	if err != nil {
		t.Fatalf("final ActiveStopLossSnapshot: %v", err)
	}
	activeIDs := map[proto.StopLossDirectiveID]bool{}
	for _, item := range finalSnap.Directives {
		activeIDs[item.ID] = true
	}
	for w := range workers {
		want := proto.StopLossDirectiveID(fmt.Sprintf("sl-conc-%d", w))
		if !activeIDs[want] {
			t.Fatalf("concurrent run lost active directive %s; finalSnap=%+v", want, finalSnap)
		}
	}
}
