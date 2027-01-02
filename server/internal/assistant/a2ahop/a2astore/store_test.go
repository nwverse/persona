package a2astore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func connectTestDB(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func openStore(t testing.TB) *Store {
	t.Helper()
	d := connectTestDB(t)
	h := db.NewExecutor(d)
	if _, err := h.Exec(context.Background(), `TRUNCATE a2a_tasks`); err != nil {
		t.Fatal(err)
	}
	return NewFromDB(d)
}

type a2aStoreProvider struct{ s *Store }

func (p a2aStoreProvider) A2AStoreHandle() *Store { return p.s }

type customA2AReader struct {
	called bool
}

func (c *customA2AReader) A2AGet(_ context.Context, _ string) (*A2ARow, error) {
	c.called = true
	return &A2ARow{ID: "custom"}, nil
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
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(a2aStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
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
	type getter interface {
		A2AGet(context.Context, string) (*A2ARow, error)
	}
	if _, ok := Resolve[getter](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[getter]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[getter]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}
	// Custom fake is returned directly without wrapping.
	custom := &customA2AReader{}
	gotCustom, ok := Resolve[getter](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	// Raw *db.DB adapts through StoreOf and fails closed with ErrNilExecutor on detached DB.
	gotDB, ok := Resolve[getter](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.A2AGet(context.Background(), "task-1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB A2AGet err = %v, want db.ErrNilExecutor", err)
	}
	// db.SQLHandle adapts through StoreOf too.
	gotHandle, ok := Resolve[getter](db.NewExecutor(&db.DB{}))
	if !ok || gotHandle == nil {
		t.Fatalf("Resolve(db.SQLHandle) = (%v, %v), want adapted *Store", gotHandle, ok)
	}
	if _, err := gotHandle.A2AGet(context.Background(), "task-1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached SQLHandle A2AGet err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	row := A2ARow{
		ID:            "task-nil",
		Owner:         "session:mac/src",
		Request:       "req-nil",
		Context:       "ctx-nil",
		TargetMachine: "mac",
		TargetSession: "dst",
		SourceMachine: "mac",
		SourceSession: "src",
		State:         "submitted",
		Body:          json.RawMessage(`{}`),
	}
	refs := []A2AParticipant{{Owner: "session:mac/src", Machine: "mac", Session: "src"}}

	var nilStore *Store
	cases := []struct {
		name  string
		store *Store
	}{
		{name: "nil store", store: nilStore},
		{name: "zero store", store: &Store{}},
		{name: "nil executor", store: New(nil)},
		{name: "nil db", store: NewFromDB(nil)},
		{name: "detached db", store: NewFromDB(&db.DB{})},
		{name: "zero SQLHandle", store: New(db.SQLHandle{})},
		{name: "nil *SQLHandle", store: New((*db.SQLHandle)(nil))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := func(op string, err error) {
				t.Helper()
				if !errors.Is(err, db.ErrNilExecutor) {
					t.Errorf("%s: got err=%v, want db.ErrNilExecutor", op, err)
				}
			}
			_, err := tc.store.A2ACreate(ctx, row)
			check("A2ACreate", err)
			_, err = tc.store.A2ARequest(ctx, row.Owner, row.Request)
			check("A2ARequest", err)
			_, err = tc.store.A2AGet(ctx, row.ID)
			check("A2AGet", err)
			_, err = tc.store.A2AList(ctx, row.Owner, row.TargetMachine, row.TargetSession, "", "", "", false, nil, 10)
			check("A2AList", err)
			updateRow := row
			_, err = tc.store.A2AUpdate(ctx, &updateRow, now, nil)
			check("A2AUpdate", err)
			_, err = tc.store.A2ACount(ctx, row.Owner, row.TargetMachine, row.TargetSession, "", "", nil)
			check("A2ACount", err)
			check("A2AReady", tc.store.A2AReady(ctx, row.TargetMachine, row.TargetSession))
			_, err = tc.store.A2AClaim(ctx, 5)
			check("A2AClaim", err)
			_, err = tc.store.A2ALaunchesForTargets(ctx, row.TargetMachine, []string{row.TargetSession})
			check("A2ALaunchesForTargets", err)
			_, err = tc.store.A2ADispatches(ctx, row.Owner, row.TargetMachine, row.TargetSession, now)
			check("A2ADispatches", err)
			_, err = tc.store.A2AWaitingParticipants(ctx, refs)
			check("A2AWaitingParticipants", err)
		})
	}
}
