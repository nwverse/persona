package usagestore

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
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

func openUsageStore(t testing.TB) (*Store, db.SQLHandle) {
	t.Helper()
	d := connectTestDB(t)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return NewFromDB(d), db.NewExecutor(d)
}

type usageStoreProvider struct{ s *Store }

func (p usageStoreProvider) UsageStore() *Store { return p.s }

func TestStoreOf(t *testing.T) {
	if got := StoreOf(nil); got != nil {
		t.Fatalf("StoreOf(nil) = %v, want nil", got)
	}
	if got := StoreOf((*Store)(nil)); got != nil {
		t.Fatalf("StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	if got := StoreOf((*db.DB)(nil)); got != nil {
		t.Fatalf("StoreOf((*db.DB)(nil)) = %v, want nil", got)
	}
	if got := StoreOf((*db.SQLHandle)(nil)); got != nil {
		t.Fatalf("StoreOf((*db.SQLHandle)(nil)) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}
	direct := NewFromDB(&db.DB{})
	if got := StoreOf(direct); got != direct {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, direct)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil *Store")
	}
	h := db.NewExecutor(&db.DB{})
	if got := StoreOf(h); got == nil {
		t.Fatal("StoreOf(SQLHandle) = nil, want non-nil *Store")
	}
	if got := StoreOf(&h); got == nil {
		t.Fatal("StoreOf(*SQLHandle) = nil, want non-nil *Store")
	}
	if got := StoreOf(usageStoreProvider{s: direct}); got != direct {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, direct)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Hour)
	bounds := []time.Time{now.Add(-time.Hour), now}
	bucket := proto.UsageBucket{Minute: now.Add(-time.Minute).Unix(), Model: "m", Output: 1, Requests: 1}
	dir := proto.UsageDir{Dir: "~/app", Project: "git:github.com/acme/app"}

	for _, tc := range []struct {
		name  string
		store *Store
	}{
		{"nil_store", nil},
		{"zero_store", &Store{}},
		{"nil_exec", New(nil)},
		{"nil_db", NewFromDB(nil)},
		{"detached_db", NewFromDB(&db.DB{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.store.AddUsage(ctx, "m1", []proto.UsageBucket{bucket}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("AddUsage() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.RecentRuntimeUsage(ctx, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RecentRuntimeUsage() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.PutUsage(ctx, "m1", []proto.UsageBucket{bucket}, time.Time{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutUsage() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.PutUsages(ctx, []UsageWrite{{Machine: "m1", Buckets: []proto.UsageBucket{bucket}}}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutUsages() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.RollupUsage(ctx, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RollupUsage() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.RollupUsageHours(ctx, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RollupUsageHours() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.PruneUsage(ctx, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PruneUsage() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageSeries(ctx, "m1", bounds[0], bounds[1], 60); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageSeries() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageSpans(ctx, bounds, UsageSum); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageSpans() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageDirs(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageDirs() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.PutUsageDirs(ctx, "m1", []proto.UsageDir{dir}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutUsageDirs() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageDirSpans(ctx, bounds, false, nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageDirSpans() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageBackfill(ctx, "m1", "claude"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageBackfill() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.PutUsageBackfill(ctx, "m1", []string{"claude"}, []proto.UsageBucket{bucket}, now, false); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutUsageBackfill() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.PutUsageBackfillZst(ctx, "m1", []string{"codex"}, []proto.UsageBucket{bucket}, now, false); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutUsageBackfillZst() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageDirectionSpans(ctx, bounds[0], bounds[1]); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageDirectionSpans() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageBucketsRange(ctx, bounds[0], bounds[1], nil, nil, nil, nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageBucketsRange() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UsageSessionShardsRange(ctx, bounds[0], bounds[1], nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UsageSessionShardsRange() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.DeleteUsageSessionShardsBefore(ctx, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DeleteUsageSessionShardsBefore() err = %v, want ErrNilExecutor", err)
			}
		})
	}
}
