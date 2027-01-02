package repositorystore

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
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
