package spacedocstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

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

type spaceDocStoreProvider struct{ s *Store }

func (p spaceDocStoreProvider) SpaceDocStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct {
	*db.DB
}

type dbOverrideLikeWrapper struct {
	*db.DB
	over any
}

type customSpaceDocReader struct {
	called bool
}

func (c *customSpaceDocReader) SpaceDoc(_ context.Context, slug string) (SpaceDoc, error) {
	c.called = true
	return SpaceDoc{Slug: slug, Revision: 1, Digest: "custom"}, nil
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
	if got := StoreOf(&embeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&embeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(spaceDocStoreProvider{s: s}); got != s {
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
	type reader interface {
		SpaceDoc(context.Context, string) (SpaceDoc, error)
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
	if _, ok := Resolve[reader]((*customSpaceDocReader)(nil)); ok {
		t.Fatal("Resolve((*customSpaceDocReader)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}
	custom := &customSpaceDocReader{}
	gotCustom, ok := Resolve[reader](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	gotDB, ok := Resolve[reader](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.SpaceDoc(t.Context(), "qa-plain"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB SpaceDoc err = %v, want db.ErrNilExecutor", err)
	}
	gotEmbedded, ok := Resolve[reader](embeddedDBWrapper{DB: &db.DB{}})
	if !ok || gotEmbedded == nil {
		t.Fatalf("Resolve(embeddedDBWrapper) = (%v, %v), want adapted *Store", gotEmbedded, ok)
	}
	if _, err := gotEmbedded.SpaceDoc(t.Context(), "qa-plain"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted embeddedDBWrapper SpaceDoc err = %v, want db.ErrNilExecutor", err)
	}
	gotHandle, ok := Resolve[reader](db.NewExecutor(&db.DB{}))
	if !ok || gotHandle == nil {
		t.Fatalf("Resolve(db.SQLHandle) = (%v, %v), want adapted *Store", gotHandle, ok)
	}
	if _, err := gotHandle.SpaceDoc(t.Context(), "qa-plain"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached SQLHandle SpaceDoc err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := t.Context()
	doc := SpaceDoc{Slug: "qa-plain", Digest: strings.Repeat("a", 64), Epoch: strings.Repeat("b", 32), Revision: 1}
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
			if _, err := tc.store.SpaceDoc(ctx, "qa-plain"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("SpaceDoc err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.InitSpaceDoc(ctx, doc); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("InitSpaceDoc err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.ChangeSpaceDoc(ctx, doc, doc, "human", ""); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ChangeSpaceDoc err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.MergeSpaceDoc(ctx, doc, doc, doc); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("MergeSpaceDoc err = %v, want db.ErrNilExecutor", err)
			}
			if err := tc.store.MarkSpaceSynced(ctx, doc, "node-a"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("MarkSpaceSynced err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.SpaceNodeSync(ctx, "qa-plain", "node-a"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("SpaceNodeSync err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.SpaceDocHistory(ctx, "qa-plain"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("SpaceDocHistory err = %v, want db.ErrNilExecutor", err)
			}
			if _, err := tc.store.ProvisionalSpaces(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("ProvisionalSpaces err = %v, want db.ErrNilExecutor", err)
			}
			if err := tc.store.RotateSpaceEpoch(ctx, "qa-plain", doc.Epoch); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("RotateSpaceEpoch err = %v, want db.ErrNilExecutor", err)
			}
		})
	}
}

func TestSpaceDocCAS(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	rawDB, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rawDB.Close)
	if err := rawDB.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	d := StoreOf(dbOverrideLikeWrapper{DB: rawDB, over: struct{}{}})
	if d == nil {
		t.Fatal("StoreOf(dbOverrideLikeWrapper) = nil")
	}
	ctx := t.Context()
	v, err := d.InitSpaceDoc(ctx, SpaceDoc{Slug: "qa-plain", Source: "template", Digest: strings.Repeat("a", 64), Provisional: true})
	if err != nil || len(v.Epoch) != 32 || v.Revision != 1 {
		t.Fatal(v, err)
	}
	if _, err = d.ChangeSpaceDoc(ctx, v, v, "human", ""); !errors.Is(err, ErrSpaceDocProvisional) {
		t.Fatal(err)
	}
	if p, err := d.ProvisionalSpaces(ctx); err != nil || len(p) != 1 {
		t.Fatal(p, err)
	}
	v, err = d.ChangeSpaceDoc(ctx, v, v, "adopt", "")
	if err != nil || v.Provisional {
		t.Fatal(v, err)
	}
	base := v
	for i := 1; i <= 23; i++ {
		next := v
		next.Content, next.Digest, next.Source = fmt.Sprint(i), fmt.Sprintf("%064x", i), "human_edit"
		v, err = d.ChangeSpaceDoc(ctx, v, next, "human", "")
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = d.ChangeSpaceDoc(ctx, base, v, "human", ""); !errors.Is(err, ErrSpaceDocChanged) {
		t.Fatal(err)
	}
	h, err := d.SpaceDocHistory(ctx, v.Slug)
	if err != nil || len(h) != 20 || h[19].Revision != 4 {
		t.Fatal(h, err)
	}
	if err = d.RotateSpaceEpoch(ctx, v.Slug, v.Epoch); err != nil {
		t.Fatal(err)
	}
	if err = d.RotateSpaceEpoch(ctx, v.Slug, v.Epoch); !errors.Is(err, ErrSpaceDocChanged) {
		t.Fatal(err)
	}
}

func TestSpaceNodeSync(t *testing.T) {
	d, ctx := openStore(t), t.Context()
	v, err := d.InitSpaceDoc(ctx, SpaceDoc{Slug: "qa-plain", Source: "imported_node", Machine: "node-a", Digest: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	next := v
	next.Content, next.Digest = "new", strings.Repeat("b", 64)
	next, err = d.ChangeSpaceDoc(ctx, v, next, "human", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = d.MarkSpaceSynced(ctx, v, "node-a"); !errors.Is(err, ErrSpaceDocChanged) {
		t.Fatal(err)
	}
	if err = d.MarkSpaceSynced(ctx, next, "node-b"); err != nil {
		t.Fatal(err)
	}
	for m, want := range map[string]string{"node-a": v.Digest, "node-b": next.Digest, "node-c": ""} {
		if got, err := d.SpaceNodeSync(ctx, v.Slug, m); err != nil || got != want {
			t.Fatal(m, got, err)
		}
	}
}
