package substore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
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

func openSubscriptions(t testing.TB) (*Store, *db.DB, db.SQLHandle) {
	t.Helper()
	d := connectTestDB(t)
	h := db.NewExecutor(d)
	if _, err := h.Exec(context.Background(), `TRUNCATE subscriptions CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewFromDB(d), d, h
}

type subStoreProvider struct{ s *Store }

func (p subStoreProvider) SubStore() *Store { return p.s }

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
	if got := StoreOf(subStoreProvider{s: s}); got != s {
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

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	row := SubscriptionRow{
		ID:        "sub_nil",
		Connector: "example",
		Source:    "notices",
		Revision:  1,
		Data:      []byte(`{}`),
		CreatedAt: now,
		UpdatedAt: now,
	}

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
			_, err := tc.store.Subscriptions(ctx)
			check("Subscriptions", err)
			_, err = tc.store.Subscription(ctx, "sub_nil")
			check("Subscription", err)
			check("CreateSubscription", tc.store.CreateSubscription(ctx, row))
			_, err = tc.store.UpdateSubscription(ctx, row, 1)
			check("UpdateSubscription", err)
			check("UpdateSubscriptionWithPushes", tc.store.UpdateSubscriptionWithPushes(ctx, "sub_nil", now, func(SubscriptionRow) ([]byte, []assistantwire.Notification, error) {
				return nil, nil, nil
			}))
			check("DeleteSubscription", tc.store.DeleteSubscription(ctx, "sub_nil"))
			_, err = tc.store.DeleteSubscriptionAt(ctx, "sub_nil", 1)
			check("DeleteSubscriptionAt", err)
			_, err = tc.store.LeaseSubscription(ctx, "sub_nil", now, now.Add(time.Minute))
			check("LeaseSubscription", err)
			_, err = tc.store.SubscriptionSeen(ctx, "sub_nil", []string{"u1"})
			check("SubscriptionSeen", err)
			check("CommitSubscriptionRun", tc.store.CommitSubscriptionRun(ctx, "sub_nil", keepData, nil, nil, nil, now))
			_, err = tc.store.SubscriptionItems(ctx, "sub_nil", SubscriptionItemsQuery{Limit: 10})
			check("SubscriptionItems", err)
			_, err = tc.store.SubscriptionItem(ctx, "sub_nil", "u1")
			check("SubscriptionItem", err)
			check("PruneSubscriptionItems", tc.store.PruneSubscriptionItems(ctx, "sub_nil", now, nil))
		})
	}
}

// A subscription's revision guards updates, its lease keeps a second run out, and a run's keys, items and data are
// written together; deleting it takes its keys and items with it.
func TestSubscriptionsRevisionLeaseAndRun(t *testing.T) {
	s, _, _ := openSubscriptions(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	row := SubscriptionRow{ID: "sub_a", Connector: "example", Source: "notices", Revision: 1, Data: []byte(`{"label":"Notices"}`),
		CreatedAt: now, UpdatedAt: now}
	if err := s.CreateSubscription(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.Revision, row.Data = 2, []byte(`{"label":"Office"}`)
	if ok, err := s.UpdateSubscription(ctx, row, 1); err != nil || !ok {
		t.Fatalf("update at its revision: %v %v", ok, err)
	}
	if ok, _ := s.UpdateSubscription(ctx, row, 1); ok {
		t.Fatal("an update at a stale revision was written")
	}
	if ok, _ := s.LeaseSubscription(ctx, "sub_a", now, now.Add(5*time.Minute)); !ok {
		t.Fatal("no lease")
	}
	if ok, _ := s.LeaseSubscription(ctx, "sub_a", now.Add(time.Minute), now.Add(6*time.Minute)); ok {
		t.Fatal("a second lease while the first holds")
	}
	merge := func(data []byte, revision int64, _ map[string]bool) ([]byte, error) {
		if revision != 2 {
			return nil, fmt.Errorf("revision %d", revision)
		}
		return []byte(`{"label":"Office","since":"x"}`), nil
	}
	seen := []SubscriptionSeenRow{{UID: "n1", ContentHash: "h1"}, {UID: "n2", ContentHash: "h2"}}
	items := []SubscriptionItemRow{{UID: "n1", Data: []byte(`{"title":"One"}`)}, {UID: "n2", Data: []byte(`{"title":"Two"}`)}}
	if err := s.CommitSubscriptionRun(ctx, "sub_a", merge, seen, items, nil, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Subscription(ctx, "sub_a")
	if err != nil || got == nil || got.LeaseUntil != nil || string(got.Data) != `{"label":"Office","since":"x"}` {
		t.Fatalf("after the run: %+v %v", got, err)
	}
	known, _ := s.SubscriptionSeen(ctx, "sub_a", []string{"n1", "n2", "n3"})
	if !known["n1"] || !known["n2"] || known["n3"] {
		t.Fatalf("seen: %v", known)
	}
	// The same keys again add no item; the first run's items are kept in order. One read in the source since is marked
	// seen (#6176), the other left as it was; a uid held by no item marks nothing.
	if err := s.CommitSubscriptionRun(ctx, "sub_a", merge, seen[:1], items[:1], []string{"n1", "gone"}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	kept, err := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{Limit: 10})
	if err != nil || len(kept) != 2 || kept[0].UID != "n1" || kept[0].Seq >= kept[1].Seq || !kept[0].CreatedAt.Equal(now) {
		t.Fatalf("items: %+v %v", kept, err)
	}
	if r, err := s.SubscriptionItem(ctx, "sub_a", "n2"); err != nil || r == nil || r.UID != "n2" || r.Seq != kept[1].Seq {
		t.Fatalf("the held item n2: %+v %v", r, err)
	}
	if r, err := s.SubscriptionItem(ctx, "sub_a", "gone"); err != nil || r != nil {
		t.Fatalf("an item it doesn't hold: %+v %v", r, err)
	}
	var one, two map[string]any
	if json.Unmarshal(kept[0].Data, &one) != nil || one["seen"] != true || one["title"] != "One" ||
		json.Unmarshal(kept[1].Data, &two) != nil || two["seen"] != nil || two["title"] != "Two" {
		t.Fatalf("seen marks: %s %s", kept[0].Data, kept[1].Data)
	}
	// The cursor and the window pick: after the first one; the newest one; none stored since later.
	if after, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{After: kept[0].Seq, Limit: 10}); len(after) != 1 || after[0].UID != "n2" {
		t.Fatalf("after the first: %+v", after)
	}
	if newest, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{Limit: 1, Newest: true}); len(newest) != 1 || newest[0].UID != "n2" {
		t.Fatalf("the newest: %+v", newest)
	}
	if later, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{Since: now.Add(time.Second), Limit: 10}); len(later) != 0 {
		t.Fatalf("stored since later: %+v", later)
	}
	// A third run's item stays when the older ones are pruned; the keys stay too.
	if err := s.CommitSubscriptionRun(ctx, "sub_a", merge, []SubscriptionSeenRow{{UID: "n3", ContentHash: "h3"}},
		[]SubscriptionItemRow{{UID: "n3", Data: []byte(`{"title":"Three"}`)}}, nil, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Picked by uid (a things recipe's latest answer, #13637): only those; none asked, none.
	if picked, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{UIDs: []string{"n3", "n1", "gone"}}); len(picked) != 2 ||
		picked[0].UID != "n1" || picked[1].UID != "n3" {
		t.Fatalf("picked by uid: %+v", picked)
	}
	if picked, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{UIDs: []string{}}); len(picked) != 0 {
		t.Fatalf("picked by no uid: %+v", picked)
	}
	// Pruning keeps the ones asked to stay however old (a things recipe's latest answer), then takes them when not.
	if err := s.PruneSubscriptionItems(ctx, "sub_a", now.Add(time.Minute), []string{"n2"}); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{Limit: 10}); len(left) != 2 || left[0].UID != "n2" || left[1].UID != "n3" {
		t.Fatalf("after pruning, n2 kept: %+v", left)
	}
	if err := s.PruneSubscriptionItems(ctx, "sub_a", now.Add(time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{Limit: 10}); len(left) != 1 || left[0].UID != "n3" {
		t.Fatalf("after pruning: %+v", left)
	}
	if known, _ := s.SubscriptionSeen(ctx, "sub_a", []string{"n1"}); !known["n1"] {
		t.Fatal("pruning items took their keys")
	}
	// A run that fails to merge keeps nothing.
	bad := func([]byte, int64, map[string]bool) ([]byte, error) { return nil, fmt.Errorf("no") }
	if err := s.CommitSubscriptionRun(ctx, "sub_a", bad, []SubscriptionSeenRow{{UID: "n9", ContentHash: "h"}}, nil, nil, now); err == nil {
		t.Fatal("a failed merge committed")
	}
	if known, _ := s.SubscriptionSeen(ctx, "sub_a", []string{"n9"}); known["n9"] {
		t.Fatal("a failed run kept its keys")
	}
	if err := s.DeleteSubscription(ctx, "sub_a"); err != nil {
		t.Fatal(err)
	}
	if kept, _ := s.SubscriptionItems(ctx, "sub_a", SubscriptionItemsQuery{Limit: 10}); len(kept) != 0 {
		t.Fatal("deleting kept the items")
	}
	if known, _ := s.SubscriptionSeen(ctx, "sub_a", []string{"n1"}); known["n1"] {
		t.Fatal("deleting kept the keys")
	}
	// A run of a deleted subscription keeps nothing and is no error.
	if err := s.CommitSubscriptionRun(ctx, "sub_a", merge, seen, items, nil, now); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteSubscriptionAtRevision(t *testing.T) {
	s, _, _ := openSubscriptions(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	row := SubscriptionRow{ID: "sub_delete_at", Connector: "example", Source: "notices", Revision: 3, Data: []byte(`{}`),
		CreatedAt: now, UpdatedAt: now}
	if err := s.CreateSubscription(ctx, row); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteSubscriptionAt(ctx, row.ID, row.Revision-1); err != nil || ok {
		t.Fatalf("stale delete = %v, %v", ok, err)
	}
	if got, err := s.Subscription(ctx, row.ID); err != nil || got == nil || got.Revision != row.Revision {
		t.Fatalf("stale delete changed the row: %+v, %v", got, err)
	}
	if ok, err := s.DeleteSubscriptionAt(ctx, row.ID, row.Revision); err != nil || !ok {
		t.Fatalf("fresh delete = %v, %v", ok, err)
	}
	if got, err := s.Subscription(ctx, row.ID); err != nil || got != nil {
		t.Fatalf("fresh delete left the row: %+v, %v", got, err)
	}
}

// Old keys are dropped: past 400 days, and beyond the newest 5000.
func TestSubscriptionSeenIsPruned(t *testing.T) {
	s, _, h := openSubscriptions(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	if err := s.CreateSubscription(ctx, SubscriptionRow{ID: "sub_b", Connector: "example", Source: "notices", Revision: 1,
		Data: []byte(`{}`), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	keep := func(data []byte, _ int64, _ map[string]bool) ([]byte, error) { return data, nil }
	if err := s.CommitSubscriptionRun(ctx, "sub_b", keep, []SubscriptionSeenRow{{UID: "old", ContentHash: "h"}}, nil, nil,
		now.Add(-401*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var batch []SubscriptionSeenRow
	for i := range subscriptionSeenKeep + 10 {
		batch = append(batch, SubscriptionSeenRow{UID: fmt.Sprintf("k%05d", i), ContentHash: "h"})
	}
	if err := s.CommitSubscriptionRun(ctx, "sub_b", keep, batch, nil, nil, now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.QueryRow(ctx, `SELECT count(*) FROM subscription_seen WHERE subscription_id = 'sub_b'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != subscriptionSeenKeep {
		t.Fatalf("kept %d keys, want %d", n, subscriptionSeenKeep)
	}
	if known, _ := s.SubscriptionSeen(ctx, "sub_b", []string{"old"}); known["old"] {
		t.Fatal("a key older than 400 days was kept")
	}
}

func TestSourceSyncSubscriptionReceiptSurvivesConcurrentEdit(t *testing.T) {
	s, d, _ := openSubscriptions(t)
	ctx := t.Context()
	at := time.Now().UTC()
	row := SubscriptionRow{ID: "sub_sync", Connector: "example", Source: "notices", Revision: 1,
		Data: []byte("{\"label\":\"Original\",\"triage_rules\":\"one\\u0000two\",\"keep\":{}}"), CreatedAt: at, UpdatedAt: at}
	if err := s.CreateSubscription(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSubscriptionWithPushes(ctx, row.ID, at, func(current SubscriptionRow) ([]byte, []assistantwire.Notification, error) {
		if current.Revision != 1 {
			t.Fatalf("locked revision = %d", current.Revision)
		}
		data := []byte("{\"label\":\"Original\",\"keep\":{\"last_sync_p1_at\":\"2026-12-03T06:00:00Z\"}}")
		return data, []assistantwire.Notification{{ID: "source_sync_subscription_example", Kind: assistantwire.NotifyPush, Level: assistantwire.LevelP1}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// A user edit began before this worker recorded its receipt, while the
	// public recipe revision was still the same.
	row.Revision, row.Data = 2, []byte("{\"label\":\"Edited\",\"triage_rules\":\"one\\u0000two\",\"keep\":{}}")
	if ok, err := s.UpdateSubscription(ctx, row, 1); err != nil || !ok {
		t.Fatalf("update: %v %v", ok, err)
	}
	fresh, err := s.Subscription(ctx, row.ID)
	if err != nil || fresh == nil {
		t.Fatalf("load: %v %v", fresh, err)
	}
	if !bytes.Contains(fresh.Data, []byte("Edited")) || !bytes.Contains(fresh.Data, []byte("last_sync_p1_at")) {
		t.Fatalf("edit or receipt lost: %s", fresh.Data)
	}
	items, err := d.OutboxItems(ctx, 10)
	if err != nil || !slices.ContainsFunc(items, func(it db.OutboxItem) bool { return it.ID == "source_sync_subscription_example" }) {
		t.Fatalf("pending push missing: %v %v", items, err)
	}
}
