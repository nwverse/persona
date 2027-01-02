package repositorystore

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistant/startops/startopstore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices/shareclaimstore"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/stoploss/stoplossstore"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openExisting(t testing.TB, url string) *Store {
	t.Helper()
	database, err := db.Open(context.Background(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	return New(database)
}

func open(t testing.TB) *Store {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d := openExisting(t, url)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestStoreExposesStopLossStoreHandle(t *testing.T) {
	rawDB := &db.DB{}
	repoStore := New(rawDB)
	handle := repoStore.StopLossStoreHandle()
	if handle == nil {
		t.Fatal("StopLossStoreHandle() = nil, want non-nil *stoplossstore.Store")
	}
	if got := stoplossstore.StoreOf(repoStore); got != handle {
		t.Fatalf("stoplossstore.StoreOf(repoStore) = %p, want %p", got, handle)
	}
	resolved, ok := stoplossstore.Resolve[stoploss.Store](repoStore)
	if !ok || resolved == nil {
		t.Fatalf("stoplossstore.Resolve[stoploss.Store](repoStore) = (%v, %v), want non-nil true", resolved, ok)
	}
	var nilStore *Store
	if got := stoplossstore.StoreOf(nilStore); got != nil {
		t.Fatalf("stoplossstore.StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	if _, ok := stoplossstore.Resolve[stoploss.Store](nilStore); ok {
		t.Fatal("stoplossstore.Resolve[stoploss.Store]((*Store)(nil)) succeeded, want false")
	}
}

func TestStartOpStoreHandleAndResolve(t *testing.T) {
	var nilStore *Store
	if got := nilStore.StartOpStoreHandle(); got != nil {
		t.Fatalf("nil Store.StartOpStoreHandle() = %v, want nil", got)
	}
	if got := startopstore.StoreOf(nilStore); got != nil {
		t.Fatalf("startopstore.StoreOf((*repositorystore.Store)(nil)) = %v, want nil", got)
	}
	if got := startops.StoreOf(nilStore); got != nil {
		t.Fatalf("startops.StoreOf((*repositorystore.Store)(nil)) = %v, want nil", got)
	}

	raw := &db.DB{}
	s := New(raw)
	handle := s.StartOpStoreHandle()
	if handle == nil {
		t.Fatal("StartOpStoreHandle() = nil, want non-nil *startopstore.Store")
	}
	if got := startopstore.StoreOf(s); got != handle {
		t.Fatalf("startopstore.StoreOf(s) = %p, want %p", got, handle)
	}
	resolved, ok := startopstore.Resolve[startops.Store](s)
	if !ok || resolved == nil {
		t.Fatalf("startopstore.Resolve[startops.Store](s) = (%v, %v), want non-nil", resolved, ok)
	}
	if got := startops.StoreOf(s); got == nil {
		t.Fatal("startops.StoreOf(s) = nil, want non-nil")
	}
	if _, err := resolved.AssistantStartOp(context.Background(), "op-detached"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("detached AssistantStartOp err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreExposesShareClaimStoreHandle(t *testing.T) {
	var nilStore *Store
	if got := nilStore.ShareClaimStoreHandle(); got != nil {
		t.Fatalf("nil Store.ShareClaimStoreHandle() = %v, want nil", got)
	}
	rawDB := &db.DB{}
	repoStore := New(rawDB)
	handle := repoStore.ShareClaimStoreHandle()
	if handle == nil {
		t.Fatal("ShareClaimStoreHandle() = nil, want non-nil *shareclaimstore.Store")
	}
	if got := shareclaimstore.StoreOf(repoStore); got != handle {
		t.Fatalf("shareclaimstore.StoreOf(repoStore) = %p, want %p", got, handle)
	}
	type originStore interface {
		PutTaskPlanShareOrigin(context.Context, string, string, string) error
		TaskPlanShareOrigin(context.Context, string) (*shareclaimstore.TaskPlanShareOrigin, error)
	}
	resolved, ok := shareclaimstore.Resolve[originStore](repoStore)
	if !ok || resolved == nil {
		t.Fatalf("shareclaimstore.Resolve[originStore](repoStore) = (%v, %v), want non-nil true", resolved, ok)
	}
	if got := shareclaimstore.StoreOf(nilStore); got != nil {
		t.Fatalf("shareclaimstore.StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	if _, ok := shareclaimstore.Resolve[originStore](nilStore); ok {
		t.Fatal("shareclaimstore.Resolve[originStore]((*Store)(nil)) succeeded, want false")
	}
}
