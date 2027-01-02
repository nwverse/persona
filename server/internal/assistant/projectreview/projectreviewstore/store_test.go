package projectreviewstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openStore(t testing.TB) *Store {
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
	return NewFromDB(d)
}

func managerCheckValues(t *testing.T, name string) []string {
	t.Helper()
	pattern := regexp.MustCompile(`(?is)CONSTRAINT\s+` + regexp.QuoteMeta(name) + `\s+CHECK\s*\(\s*\w+\s+IN\s*\(([^)]*)\)\s*\)`)
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "db", "migrations", "manager", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no manager migrations found: %v", err)
	}
	var found [][]string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pattern.FindAllStringSubmatch(string(raw), -1) {
			var values []string
			for _, v := range regexp.MustCompile(`'((?:[^']|'')*)'`).FindAllStringSubmatch(m[1], -1) {
				values = append(values, strings.ReplaceAll(v[1], "''", "'"))
			}
			found = append(found, values)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d manager migrations add constraint %s, want 1", len(found), name)
	}
	return found[0]
}

type projectReviewStoreProvider struct{ s *Store }

func (p projectReviewStoreProvider) ProjectReviewStoreHandle() *Store { return p.s }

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

type customProjectReviewReader struct {
	called bool
}

func (c *customProjectReviewReader) NextProjectReview(_ context.Context, _ string) (ProjectReviewDelivery, bool, error) {
	c.called = true
	return ProjectReviewDelivery{ID: "custom"}, true, nil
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
	if got := StoreOf(projectReviewStoreProvider{s: s}); got != s {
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
	type reader interface {
		NextProjectReview(context.Context, string) (ProjectReviewDelivery, bool, error)
	}
	if _, ok := Resolve[reader](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*customProjectReviewReader)(nil)); ok {
		t.Fatal("Resolve((*customProjectReviewReader)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}

	custom := &customProjectReviewReader{}
	gotCustom, ok := Resolve[reader](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	d, found, err := gotCustom.NextProjectReview(t.Context(), "target")
	if err != nil || !found || d.ID != "custom" || !custom.called {
		t.Fatalf("custom NextProjectReview = (%+v, %v, %v), called=%v", d, found, err, custom.called)
	}

	s := NewFromDB(&db.DB{})
	gotProvider, ok := Resolve[reader](projectReviewStoreProvider{s: s})
	if !ok || gotProvider != s {
		t.Fatalf("Resolve(provider) = (%v, %v), want (%p, true)", gotProvider, ok, s)
	}

	gotDB, ok := Resolve[reader](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, _, err := gotDB.NextProjectReview(t.Context(), "target"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB NextProjectReview err = %v, want db.ErrNilExecutor", err)
	}

	gotEmbedded, ok := Resolve[reader](dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}})
	if !ok || gotEmbedded == nil {
		t.Fatalf("Resolve(dbOverrideLikeWrapper) = (%v, %v), want adapted *Store", gotEmbedded, ok)
	}
	if _, _, err := gotEmbedded.NextProjectReview(t.Context(), "target"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted dbOverrideLikeWrapper NextProjectReview err = %v, want db.ErrNilExecutor", err)
	}

	gotNested, ok := Resolve[reader](&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}})
	if !ok || gotNested == nil {
		t.Fatalf("Resolve(nestedEmbeddedDBWrapper) = (%v, %v), want adapted *Store", gotNested, ok)
	}
	if _, _, err := gotNested.NextProjectReview(t.Context(), "target"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted nestedEmbeddedDBWrapper NextProjectReview err = %v, want db.ErrNilExecutor", err)
	}

	gotHandle, ok := Resolve[reader](db.NewExecutor(&db.DB{}))
	if !ok || gotHandle == nil {
		t.Fatalf("Resolve(db.SQLHandle) = (%v, %v), want adapted *Store", gotHandle, ok)
	}
	if _, _, err := gotHandle.NextProjectReview(t.Context(), "target"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached SQLHandle NextProjectReview err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	var (
		nilStore  *Store
		nilDB     *db.DB
		nilHandle *db.SQLHandle
		nilExec   *typedNilExecutor
	)
	cases := []struct {
		name  string
		store *Store
	}{
		{name: "nil store", store: nilStore},
		{name: "zero store", store: &Store{}},
		{name: "nil executor", store: New(nil)},
		{name: "typed nil executor", store: New(nilExec)},
		{name: "typed nil SQLHandle", store: New(nilHandle)},
		{name: "zero SQLHandle", store: New(db.SQLHandle{})},
		{name: "nil DB", store: NewFromDB(nilDB)},
		{name: "detached DB", store: NewFromDB(&db.DB{})},
		{name: "raw typed nil executor field", store: &Store{exec: nilExec}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if queued, err := tc.store.RecordProjectReview(ctx, "id-1", "target", "binding", json.RawMessage(`{"kind":"owner_input"}`), "", now); queued || !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("RecordProjectReview = (%v, %v), want (false, db.ErrNilExecutor)", queued, err)
			}
			if _, ok, err := tc.store.NextProjectReview(ctx, "target"); ok || !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("NextProjectReview = (_, %v, %v), want (_, false, db.ErrNilExecutor)", ok, err)
			}
			if err := tc.store.RetryProjectReview(ctx, "id-1", now, "target_not_ready"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("RetryProjectReview err = %v, want db.ErrNilExecutor", err)
			}
			if err := tc.store.SettleProjectReview(ctx, "id-1", "review_receipt_no_change"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("SettleProjectReview err = %v, want db.ErrNilExecutor", err)
			}
			if err := tc.store.ReserveProjectReviewHistory(ctx, "id-1", 10, false); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ReserveProjectReviewHistory err = %v, want db.ErrNilExecutor", err)
			}
			if err := tc.store.DowngradeProjectReview(ctx, "id-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("DowngradeProjectReview err = %v, want db.ErrNilExecutor", err)
			}
			if n, err := tc.store.BeginProjectReviewSend(ctx, "id-1"); n != 0 || !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("BeginProjectReviewSend = (%d, %v), want (0, db.ErrNilExecutor)", n, err)
			}
			if err := tc.store.ConfirmProjectReviewSend(ctx, "id-1", 1, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ConfirmProjectReviewSend err = %v, want db.ErrNilExecutor", err)
			}
			if err := tc.store.AdvanceProjectReviewHistory(ctx, "id-1", 20); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("AdvanceProjectReviewHistory err = %v, want db.ErrNilExecutor", err)
			}
		})
	}
}

// A blocking episode collapses later blocked observations until newer work closes it.
func TestProjectReviewEpisodeObservations(t *testing.T) {
	d, ctx := openStore(t), t.Context()
	// Sub-microsecond digits: the fleet and transcripts carry nanoseconds, Postgres keeps microseconds.
	at := time.Date(2026, 11, 20, 10, 0, 0, 123456789, time.UTC)
	event := func(kind string) json.RawMessage { return json.RawMessage(`{"kind":"` + kind + `"}`) }
	record := func(binding, id, kind, phase string, at time.Time) bool {
		t.Helper()
		queued, err := d.RecordProjectReview(ctx, id, "target", binding, event(kind), phase, at)
		if err != nil {
			t.Fatal(err)
		}
		return queued
	}

	t.Run("replayed work with nanoseconds keeps the episode", func(t *testing.T) {
		if !record("replay", "replay-1", "waiting_for_owner", "blocked", at) {
			t.Fatal("first blocked observation was not queued")
		}
		// The same row seen again after a restart, still with its nanoseconds.
		record("replay", "replay-work", "", "working", at)
		record("replay", "replay-work", "", "working_after_reconnect", at)
		if record("replay", "replay-2", "waiting_for_owner", "blocked", at.Add(time.Second)) {
			t.Fatal("a replayed observation closed the open episode")
		}
	})

	t.Run("newer work after a reconnect closes a stall", func(t *testing.T) {
		if !record("stall", "stall-1", "stalled", "blocked", at) {
			t.Fatal("first stall was not queued")
		}
		// The first row after the manager reconnected, unchanged since the stall.
		record("stall", "stall-same", "", "working_after_reconnect", at)
		if record("stall", "stall-2", "stalled", "blocked", at.Add(time.Second)) {
			t.Fatal("an unchanged row closed the stall")
		}
		// The agent moved while the manager was away: the first row it sends is newer.
		record("stall", "stall-moved", "", "working_after_reconnect", at.Add(2*time.Minute))
		if !record("stall", "stall-3", "stalled", "blocked", at.Add(3*time.Minute)) {
			t.Fatal("newer work after a reconnect did not close the stall: the next stall was collapsed into it")
		}
	})
}

// The migration's shapes and closed outcome set accept what the writers store and reject corrupted rows.
func TestProjectReviewAndInvestigationStorageShapes(t *testing.T) {
	d, ctx := openStore(t), t.Context()
	for _, outcome := range managerCheckValues(t, "project_review_deliveries_outcome_check") {
		queued, err := d.RecordProjectReview(ctx, "review-"+outcome, "target", "binding",
			json.RawMessage(`{"kind":"owner_input"}`), "", time.Now())
		if err != nil || !queued {
			t.Fatalf("record outcome %q: queued=%v err=%v", outcome, queued, err)
		}
		if outcome != "" {
			if err := d.SettleProjectReview(ctx, "review-"+outcome, outcome); err != nil {
				t.Errorf("settle %q: %v", outcome, err)
			}
		}
	}
	if _, err := d.RecordProjectReview(ctx, "bad-shape", "target", "binding",
		json.RawMessage(`[]`), "", time.Now()); err == nil {
		t.Error("an array project-review event was accepted")
	}
	if _, err := d.RecordProjectReview(ctx, "bad-shape", "target", "binding",
		json.RawMessage(`{"kind":"owner_input"}`), "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := d.SettleProjectReview(ctx, "bad-shape", "not_a_recorded_outcome"); err == nil {
		t.Error("an unknown project-review outcome was accepted")
	}
}
