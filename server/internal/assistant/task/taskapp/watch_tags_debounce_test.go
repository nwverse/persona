package taskapp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestExternalFilterMatchesExactStructuredTagsOnly(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	watchListen := w.ExternalWatch{
		ID:     "w_listen",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef: providerRef,
			PreFilter: w.ExternalPreFilter{
				Kinds: []string{"group"},
				Tags:  map[string][]string{"feed_group": {"listen"}},
			},
		},
	}
	chat1Ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g_listen_1"}}
	chat2Ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g_listen_2"}}
	otherRef := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g_other"}}

	evListen1 := w.ExternalInboxEvent{Key: "e1", Ref: chat1Ref, Path: []w.ExternalRef{chat1Ref, providerRef}, Kind: "group", Tags: map[string][]string{"chat": {"g_listen_1"}, "feed_group": {"listen"}}}
	evListen2 := w.ExternalInboxEvent{Key: "e2", Ref: chat2Ref, Path: []w.ExternalRef{chat2Ref, providerRef}, Kind: "group", Tags: map[string][]string{"chat": {"g_listen_2"}, "feed_group": {"listen"}}}
	evOther := w.ExternalInboxEvent{Key: "e3", Ref: otherRef, Path: []w.ExternalRef{otherRef, providerRef}, Kind: "group", Title: "feed_group=listen", Summary: "feed_group: listen", Body: "tags: feed_group=listen", Tags: map[string][]string{"chat": {"g_other"}}}
	evDM := w.ExternalInboxEvent{Key: "e4", Ref: chat1Ref, Path: []w.ExternalRef{chat1Ref, providerRef}, Kind: "dm", Mentions: []string{"dm"}}
	evMention := w.ExternalInboxEvent{Key: "e5", Ref: chat1Ref, Path: []w.ExternalRef{chat1Ref, providerRef}, Kind: "mention", Mentions: []string{"me"}}

	if got := SelectExternalWatches(evListen1, []w.ExternalWatch{watchListen}); len(got) != 1 || got[0].ID != "w_listen" {
		t.Fatalf("listen group 1 did not match: %+v", got)
	}
	if got := SelectExternalWatches(evListen2, []w.ExternalWatch{watchListen}); len(got) != 1 || got[0].ID != "w_listen" {
		t.Fatalf("listen group 2 did not match: %+v", got)
	}
	if got := SelectExternalWatches(evOther, []w.ExternalWatch{watchListen}); len(got) != 0 {
		t.Fatalf("non-listen group matched via body text: %+v", got)
	}
	if got := SelectExternalWatches(evDM, []w.ExternalWatch{watchListen}); len(got) != 0 {
		t.Fatalf("DM matched listen group rule: %+v", got)
	}
	if got := SelectExternalWatches(evMention, []w.ExternalWatch{watchListen}); len(got) != 0 {
		t.Fatalf("mention matched listen group rule: %+v", got)
	}

	// Same key OR, different keys AND, exact match, and fail-closed on empty value list.
	orAndFilter := &w.ExternalPreFilter{
		Tags: map[string][]string{"feed_group": {"listen", "vip"}, "region": {"cn"}},
	}
	if !ExternalFilterMatches(orAndFilter, w.ExternalInboxEvent{Tags: map[string][]string{"feed_group": {"vip"}, "region": {"cn"}}}) {
		t.Fatal("expected OR within key and AND across keys to match")
	}
	if !ExternalFilterMatches(orAndFilter, w.ExternalInboxEvent{Tags: map[string][]string{"feed_group": {"VIP"}, "region": {"CN"}}}) {
		t.Fatal("expected exact case-insensitive tag value match")
	}
	if ExternalFilterMatches(orAndFilter, w.ExternalInboxEvent{Tags: map[string][]string{"feed_group": {"listen"}, "region": {"us"}}}) {
		t.Fatal("expected AND across keys to reject mismatched second key")
	}
	if ExternalFilterMatches(orAndFilter, w.ExternalInboxEvent{Tags: map[string][]string{"feed_group": {"listening"}, "region": {"cn"}}}) {
		t.Fatal("expected exact match to reject substring")
	}
	if ExternalFilterMatches(&w.ExternalPreFilter{Tags: map[string][]string{"feed_group": {}}}, evListen1) {
		t.Fatal("expected empty tag values to fail closed")
	}
}

type debounceTestStore struct {
	rows           map[string]*debounceRow
	hits           map[string]bool
	scopeCalls     int
	batchHitCalls  int
	singleHitCalls int
	hideInScope    map[string]bool
}

type debounceRow struct {
	work      w.ExternalInboxWork
	readyAt   time.Time
	completed bool
}

func newDebounceTestStore() *debounceTestStore {
	return &debounceTestStore{rows: map[string]*debounceRow{}, hits: map[string]bool{}, hideInScope: map[string]bool{}}
}

func (s *debounceTestStore) add(ev w.ExternalInboxEvent, receivedAt time.Time) {
	s.rows[ev.Key] = &debounceRow{
		work:    w.ExternalInboxWork{ExternalInboxEvent: ev, ReceivedAt: receivedAt},
		readyAt: receivedAt,
	}
}

func (s *debounceTestStore) ReadyExternalInboxEvents(_ context.Context, now time.Time, limit int) ([]w.ExternalInboxWork, error) {
	var out []w.ExternalInboxWork
	for _, r := range s.rows {
		if !r.completed && !r.readyAt.After(now) {
			out = append(out, r.work)
		}
	}
	slices.SortFunc(out, func(a, b w.ExternalInboxWork) int {
		if d := a.ReceivedAt.Compare(b.ReceivedAt); d != 0 {
			return d
		}
		return strings.Compare(a.Key, b.Key)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *debounceTestStore) PendingExternalInboxEventsForScope(
	_ context.Context,
	scope w.ExternalDebounceScope,
	afterAt time.Time,
	afterID string,
	limit int,
) ([]w.ExternalInboxWork, bool, error) {
	s.scopeCalls++
	var out []w.ExternalInboxWork
	for _, r := range s.rows {
		if r.completed || s.hideInScope[r.work.Key] {
			continue
		}
		if WatchDebounceScope(r.work.ExternalInboxEvent) != scope {
			continue
		}
		if afterID != "" {
			d := r.work.ReceivedAt.Compare(afterAt)
			if d < 0 || (d == 0 && strings.Compare(r.work.Key, afterID) <= 0) {
				continue
			}
		}
		out = append(out, r.work)
	}
	slices.SortFunc(out, func(a, b w.ExternalInboxWork) int {
		if d := a.ReceivedAt.Compare(b.ReceivedAt); d != 0 {
			return d
		}
		return strings.Compare(a.Key, b.Key)
	})
	hasMore := false
	if limit > 0 && len(out) > limit {
		hasMore = true
		out = out[:limit]
	}
	return out, hasMore, nil
}

func (s *debounceTestStore) ExistingExternalWatchHits(_ context.Context, id w.ExternalWatchID, keys []string) (map[string]bool, error) {
	s.batchHitCalls++
	found := map[string]bool{}
	for _, k := range keys {
		if s.hits[string(id)+"\x00"+k] {
			found[k] = true
		}
	}
	return found, nil
}

func (s *debounceTestStore) HasExternalWatchHit(_ context.Context, id w.ExternalWatchID, key string) (bool, error) {
	s.singleHitCalls++
	return s.hits[string(id)+"\x00"+key], nil
}

func (s *debounceTestStore) markHit(id w.ExternalWatchID, keys ...string) {
	for _, k := range keys {
		s.hits[string(id)+"\x00"+k] = true
	}
}

func (*debounceTestStore) RenewExternalInboxSweepLease(context.Context, *db.ManagerBackgroundLease, time.Duration) error {
	return nil
}
func (s *debounceTestStore) SaveExternalInboxProgress(_ context.Context, key string, when time.Time, plan *w.ExternalInboxPlan, complete bool) error {
	if r, ok := s.rows[key]; ok {
		r.readyAt = when
		r.work.Plan = plan
		r.completed = complete
	}
	return nil
}
func (*debounceTestStore) RecentExternalInboxOwners(context.Context, w.ExternalRef, string) ([]w.ExternalInboxDelivery, error) {
	return nil, nil
}

type deliveredWatchBatch struct {
	watchID   w.ExternalWatchID
	at        time.Time
	coalesced w.ExternalInboxWork
	keys      []string
}

type debounceTestHost struct {
	store     *debounceTestStore
	watches   []w.ExternalWatch
	settled   map[string]bool
	delivered []deliveredWatchBatch
}

func (*debounceTestHost) Visibility(context.Context) (*w.InboxVisibilityConfig, error) {
	return nil, nil
}
func (*debounceTestHost) LoadTodos(context.Context) error { return nil }
func (h *debounceTestHost) Gate(_ context.Context, work w.ExternalInboxWork, _ *w.InboxVisibilityConfig) (string, error) {
	if h.settled[work.Key] {
		return tierNoise, nil
	}
	return "", nil
}
func (h *debounceTestHost) Select(_ context.Context, work w.ExternalInboxWork) (ExternalSelection, error) {
	return ExternalSelection{watches: SelectExternalWatches(work.ExternalInboxEvent, h.watches)}, nil
}
func (h *debounceTestHost) Watches(_ context.Context, now time.Time, work w.ExternalInboxWork, watches []w.ExternalWatch) error {
	for _, rule := range watches {
		if h.store.hits[string(rule.ID)+"\x00"+work.Key] {
			continue
		}
		h.store.markHit(rule.ID, work.Key)
		h.delivered = append(h.delivered, deliveredWatchBatch{watchID: rule.ID, at: now, coalesced: work, keys: []string{work.Key}})
	}
	return nil
}
func (h *debounceTestHost) WatchesBatch(_ context.Context, now time.Time, watch w.ExternalWatch, batch []w.ExternalInboxWork) error {
	coalesced, keys := CoalesceExternalWatchBatch(batch)
	h.store.markHit(watch.ID, keys...)
	h.delivered = append(h.delivered, deliveredWatchBatch{watchID: watch.ID, at: now, coalesced: coalesced, keys: keys})
	return nil
}
func (*debounceTestHost) Triage(context.Context, w.ExternalTriageInput) ([]w.ExternalVerdict, error) {
	return nil, nil
}
func (*debounceTestHost) Classify(context.Context, w.ExternalInboxWork, string) error { return nil }
func (*debounceTestHost) Active(context.Context, w.ExternalInboxDelivery) bool        { return false }
func (*debounceTestHost) TodoExists(w.ExternalTargetID) bool                          { return false }
func (*debounceTestHost) SendOwner(context.Context, w.ExternalInboxWork, *w.ExternalInboxDelivery, w.ExternalDeliveryRoute, func() error) error {
	return nil
}
func (*debounceTestHost) RecordFYI(context.Context, w.ExternalInboxWork, w.ExternalInboxDelivery) error {
	return nil
}
func (*debounceTestHost) OfferTodo(context.Context, w.ExternalInboxWork) error { return nil }

func TestDispatchTrailingDebounceCoalescesSameGroupIsolatesDifferentGroupsAndSkipsDMMention(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	g1Ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g1"}}
	g2Ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g2"}}
	g1Acct2Ref := w.ExternalRef{Provider: "lark", Channel: "2", Container: w.ExternalRefNode{Kind: "chat", ID: "g1"}}
	listenWatch := w.ExternalWatch{
		ID:     "w_listen_90s",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	legacyImmediateWatch := w.ExternalWatch{
		ID:     "w_legacy_immediate",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef: providerRef,
			PreFilter:   w.ExternalPreFilter{Keywords: []string{"urgent-legacy"}},
			OnMatch:     w.ExternalWatchActionNotify,
		},
	}
	// Even a broad debounced watch with no kind filter must never delay DM or @mention.
	broadDebounceWatch := w.ExternalWatch{
		ID:     "w_broad_debounce",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Keywords: []string{"ping-me"}},
			OnMatch:         w.ExternalWatchActionNotify,
			DebounceSeconds: 90,
		},
	}

	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{listenWatch, legacyImmediateWatch, broadDebounceWatch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	// t=0: G1 msg1 (with URL1 + urgent-legacy) + DM + @mention
	store.add(w.ExternalInboxEvent{Key: "g1_m1", InboxID: "i_g1", Ref: g1Ref, Path: []w.ExternalRef{g1Ref, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "urgent-legacy deploy started", URL: "https://example.feishu.cn/m/1", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	store.add(w.ExternalInboxEvent{Key: "dm_1", InboxID: "i_dm", Ref: g1Ref, Path: []w.ExternalRef{g1Ref, providerRef}, Kind: "dm", Senders: []string{"Bob"}, Body: "ping-me direct", Mentions: []string{"dm"}, WatchOnly: true}, t0)
	store.add(w.ExternalInboxEvent{Key: "at_1", InboxID: "i_at", Ref: g1Ref, Path: []w.ExternalRef{g1Ref, providerRef}, Kind: "mention", Senders: []string{"Carol"}, Body: "ping-me @owner", Mentions: []string{"me"}, WatchOnly: true}, t0)

	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0); err != nil {
		t.Fatal(err)
	}
	// Legacy immediate watch + DM + @mention must fire immediately at t=0; listen_90s must wait.
	if len(host.delivered) != 3 {
		t.Fatalf("t=0 delivered = %d, want 3 (legacy + dm + mention): %+v", len(host.delivered), host.delivered)
	}
	for _, d := range host.delivered {
		if d.watchID == "w_listen_90s" {
			t.Fatalf("w_listen_90s fired early at t=0")
		}
	}

	// t=40s: G1 msg2 arrives (extends G1 quiet deadline to 130s); G2 msg1 arrives (G2 deadline 130s); G1 acct2 arrives (deadline 130s).
	store.add(w.ExternalInboxEvent{Key: "g1_m2", InboxID: "i_g1", Ref: g1Ref, Path: []w.ExternalRef{g1Ref, providerRef}, Kind: "group", Senders: []string{"Bob"}, Body: "error rate rising", URL: "https://example.feishu.cn/m/2", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(40*time.Second))
	store.add(w.ExternalInboxEvent{Key: "g2_m1", InboxID: "i_g2", Ref: g2Ref, Path: []w.ExternalRef{g2Ref, providerRef}, Kind: "group", Senders: []string{"Dave"}, Body: "group 2 update", URL: "https://example.feishu.cn/g2/1", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(40*time.Second))
	store.add(w.ExternalInboxEvent{Key: "g1_acct2_m1", InboxID: "i_g1_a2", Ref: g1Acct2Ref, Path: []w.ExternalRef{g1Acct2Ref, providerRef}, Kind: "group", Senders: []string{"Eve"}, Body: "acct2 update", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(40*time.Second))
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(40*time.Second)); err != nil {
		t.Fatal(err)
	}

	// t=80s: G1 msg3 arrives (extends G1 deadline to 170s); non-matching event in G2 arrives (must NOT extend G2!).
	store.add(w.ExternalInboxEvent{Key: "g1_m3", InboxID: "i_g1", Ref: g1Ref, Path: []w.ExternalRef{g1Ref, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "rollback complete", URL: "https://example.feishu.cn/m/3", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(80*time.Second))
	store.add(w.ExternalInboxEvent{Key: "g2_unmatched", InboxID: "i_g2_u", Ref: g2Ref, Path: []w.ExternalRef{g2Ref, providerRef}, Kind: "group", Senders: []string{"Zed"}, Body: "not tagged", WatchOnly: true}, t0.Add(80*time.Second))
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(80*time.Second)); err != nil {
		t.Fatal(err)
	}

	// t=90s: g1_m1's original ready_at wakes up, MUST see g1_m2/g1_m3 in durable queue and defer to 170s!
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 3 {
		t.Fatalf("t=90s unexpected delivery: %+v", host.delivered)
	}

	// t=130s: G2 (40+90) and G1-acct2 (40+90) flush independently; G1-acct1 is STILL waiting until 170s!
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(130*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 5 {
		t.Fatalf("t=130s delivered = %d, want 5: %+v", len(host.delivered), host.delivered)
	}

	// Simulate crash recovery before G1-acct1 flushes: fresh pace book at t=170s.
	var recoveredPace triagepace.Book
	if err := DispatchExternalInbox(t.Context(), host, store, &recoveredPace, nil, t0.Add(170*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 6 {
		t.Fatalf("t=170s delivered = %d, want 6: %+v", len(host.delivered), host.delivered)
	}
	g1Batch := host.delivered[5]
	if g1Batch.watchID != "w_listen_90s" || !slices.Equal(g1Batch.keys, []string{"g1_m1", "g1_m2", "g1_m3"}) {
		t.Fatalf("unexpected G1 coalesced batch: %+v", g1Batch)
	}
	for _, want := range []string{"https://example.feishu.cn/m/1", "https://example.feishu.cn/m/2", "https://example.feishu.cn/m/3", "deploy started", "error rate rising", "rollback complete"} {
		if !strings.Contains(g1Batch.coalesced.Summary, want) {
			t.Errorf("coalesced summary missing %q:\n%s", want, g1Batch.coalesced.Summary)
		}
	}

	// Subsequent sweep after completion must never double-deliver.
	if err := DispatchExternalInbox(t.Context(), host, store, &recoveredPace, nil, t0.Add(200*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 6 {
		t.Fatalf("duplicate delivery after replay: %d", len(host.delivered))
	}
}

func TestDispatchTrailingDebounceSeparatesTopicsAndSkipsSettledEvents(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	g1Main := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g1"}}
	g1TopicA := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g1"}, Item: w.ExternalRefNode{Kind: "thread", ID: "root_A"}}
	g1TopicB := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g1"}, Item: w.ExternalRefNode{Kind: "thread", ID: "root_B"}}
	watch := w.ExternalWatch{
		ID:     "w_topics",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 11, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	store.add(w.ExternalInboxEvent{Key: "main_1", InboxID: "i_m", Ref: g1Main, Path: []w.ExternalRef{g1Main, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "main chat note", URL: "https://example.feishu.cn/main", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	store.add(w.ExternalInboxEvent{Key: "topA_1", InboxID: "i_a", Ref: g1TopicA, Path: []w.ExternalRef{g1TopicA, g1Main, providerRef}, Kind: "group", Senders: []string{"Bob"}, Body: "topic A reply", URL: "https://example.feishu.cn/tA", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(10*time.Second))
	store.add(w.ExternalInboxEvent{Key: "topB_settled", InboxID: "i_b", Ref: g1TopicB, Path: []w.ExternalRef{g1TopicB, g1Main, providerRef}, Kind: "group", Senders: []string{"Carol"}, Body: "topic B handled", URL: "https://example.feishu.cn/tB", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(20*time.Second))

	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	// Owner settles Topic B before debounce expires.
	host.settled["topB_settled"] = true
	// At t=110s (scheduled wakeup from t=20s + 90s), Topic B is skipped as settled and only main_1 + topA_1 flush.
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(110*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 1 {
		t.Fatalf("delivered = %d, want 1", len(host.delivered))
	}
	d := host.delivered[0]
	if !slices.Equal(d.keys, []string{"main_1", "topA_1"}) {
		t.Fatalf("settled topic B was not skipped: keys=%+v", d.keys)
	}
	if d.coalesced.Ref.Item != (w.ExternalRefNode{}) {
		t.Fatalf("multi-topic coalesced ref kept single topic item: %+v", d.coalesced.Ref)
	}
	for _, want := range []string{"[Main chat]", "[Topic thread:root_A]", "main chat note", "topic A reply", "https://example.feishu.cn/main", "https://example.feishu.cn/tA"} {
		if !strings.Contains(d.coalesced.Summary, want) {
			t.Errorf("multi-topic summary missing %q:\n%s", want, d.coalesced.Summary)
		}
	}
	if strings.Contains(d.coalesced.Summary, "topic B handled") {
		t.Errorf("settled topic B leaked into summary:\n%s", d.coalesced.Summary)
	}
}

func TestDispatchLegacyDelayWatchCoexistsWithTrailingDebounceWatch(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	g1Ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g1"}}
	delayWatch := w.ExternalWatch{
		ID:     "w_old_delay_30s",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:  providerRef,
			PreFilter:    w.ExternalPreFilter{Kinds: []string{"group"}},
			OnMatch:      w.ExternalWatchActionNotify,
			DelaySeconds: 30,
		},
	}
	debounceWatch := w.ExternalWatch{
		ID:     "w_new_debounce_90s",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{delayWatch, debounceWatch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	store.add(w.ExternalInboxEvent{Key: "e1", InboxID: "i1", Ref: g1Ref, Path: []w.ExternalRef{g1Ref, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "msg 1", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 0 {
		t.Fatalf("t=0 delivered = %d, want 0", len(host.delivered))
	}
	// t=30s: old delay_seconds watch fires for e1; debounce watch stays deferred until 90s.
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 1 || host.delivered[0].watchID != "w_old_delay_30s" || !slices.Equal(host.delivered[0].keys, []string{"e1"}) {
		t.Fatalf("t=30s unexpected deliveries: %+v", host.delivered)
	}
	// t=40s: e2 arrives (extends debounce to 130s; delay watch for e2 due at 70s).
	store.add(w.ExternalInboxEvent{Key: "e2", InboxID: "i1", Ref: g1Ref, Path: []w.ExternalRef{g1Ref, providerRef}, Kind: "group", Senders: []string{"Bob"}, Body: "msg 2", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(40*time.Second))
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(70*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 2 || host.delivered[1].watchID != "w_old_delay_30s" || !slices.Equal(host.delivered[1].keys, []string{"e2"}) {
		t.Fatalf("t=70s unexpected deliveries: %+v", host.delivered)
	}
	// t=130s: debounce watch flushes [e1, e2] once without re-triggering old delay watch.
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(130*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 3 || host.delivered[2].watchID != "w_new_debounce_90s" || !slices.Equal(host.delivered[2].keys, []string{"e1", "e2"}) {
		t.Fatalf("t=130s unexpected deliveries: %+v", host.delivered)
	}
}

func TestDispatchTrailingDebounceOver256GlobalRowsDoesNotFlushEarly(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	chatARef := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "chat_A"}}
	watch := w.ExternalWatch{
		ID:     "w_listen_256",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 14, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	// Row #1 globally: Chat A oldest event at t=0.
	store.add(w.ExternalInboxEvent{Key: "a_001", InboxID: "i_a", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "first in A", URL: "https://example.feishu.cn/a/1", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	// Rows #2..#261 globally: 260 delayed pending events belonging to OTHER chats.
	for i := 1; i <= 260; i++ {
		otherRef := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: w.ExternalRefID(fmt.Sprintf("chat_other_%03d", i))}}
		ev := w.ExternalInboxEvent{Key: fmt.Sprintf("other_%03d", i), InboxID: w.ExternalInboxItemID(fmt.Sprintf("i_o_%03d", i)), Ref: otherRef, Path: []w.ExternalRef{otherRef, providerRef}, Kind: "group", Senders: []string{"Other"}, Body: "other chat", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}
		at := t0.Add(time.Duration(i) * 100 * time.Millisecond)
		store.rows[ev.Key] = &debounceRow{work: w.ExternalInboxWork{ExternalInboxEvent: ev, ReceivedAt: at}, readyAt: t0.Add(300 * time.Second)}
	}
	// Row #262 globally: Chat A newest event at t=60s (less than 90s before t=90s; ready_at=150s).
	store.rows["a_262"] = &debounceRow{
		work: w.ExternalInboxWork{
			ExternalInboxEvent: w.ExternalInboxEvent{Key: "a_262", InboxID: "i_a", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Bob"}, Body: "tail in A", URL: "https://example.feishu.cn/a/262", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true},
			ReceivedAt:         t0.Add(60 * time.Second),
		},
		readyAt: t0.Add(150 * time.Second),
	}

	// At t=90s, a_001 is ready while a_262 is only 30s old: MUST NOT flush early!
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 0 {
		t.Fatalf("a_001 flushed prematurely despite a_262 past global row 256: %+v", host.delivered)
	}
	if store.rows["a_001"].completed || !store.rows["a_001"].readyAt.Equal(t0.Add(150*time.Second)) {
		t.Fatalf("a_001 not deferred to 150s: completed=%v readyAt=%v", store.rows["a_001"].completed, store.rows["a_001"].readyAt)
	}

	// At t=150s (60s + 90s), Chat A flushes ONCE with BOTH [a_001, a_262] and preserves both links.
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(150*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 1 || !slices.Equal(host.delivered[0].keys, []string{"a_001", "a_262"}) {
		t.Fatalf("t=150s unexpected delivery: %+v", host.delivered)
	}
	if store.singleHitCalls != 0 {
		t.Fatalf("expected batch hit lookups only, got singleHitCalls=%d", store.singleHitCalls)
	}
}

func TestDispatchTrailingDebounceCrossPageSameChatOver256EventsAndNoRepeatedScans(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	chatARef := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "chat_burst"}}
	watch := w.ExternalWatch{
		ID:     "w_burst",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	// 270 pending rows in the SAME chat (spans 2 pages of 256): row #1 at t=0, row #270 at t=60s.
	for i := 1; i <= 270; i++ {
		at := t0.Add(time.Duration(i-1) * 100 * time.Millisecond)
		readyAt := t0.Add(90 * time.Second)
		if i == 270 {
			at = t0.Add(60 * time.Second)
			readyAt = t0.Add(150 * time.Second)
		}
		ev := w.ExternalInboxEvent{Key: fmt.Sprintf("b_%03d", i), InboxID: "i_b", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: fmt.Sprintf("msg %d", i), Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}
		store.rows[ev.Key] = &debounceRow{work: w.ExternalInboxWork{ExternalInboxEvent: ev, ReceivedAt: at}, readyAt: readyAt}
	}

	// t=90s: first 64 ready rows enter ReadyExternalInboxEvents; page-2 row b_270 (t=60s) must prevent early flush,
	// AND scope scan + batch hit query must happen ONCE for the whole sweep (not 64x!).
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 0 {
		t.Fatalf("cross-page same-chat burst flushed early: %+v", host.delivered)
	}
	if store.scopeCalls != 2 || store.batchHitCalls != 1 || store.singleHitCalls != 0 {
		t.Fatalf("redundant DB queries during 64-row sweep: scopeCalls=%d (want 2 pages), batchHitCalls=%d (want 1), singleHitCalls=%d (want 0)", store.scopeCalls, store.batchHitCalls, store.singleHitCalls)
	}

	// t=150s: quiet window expires for all 270 rows; flushes ONCE with all 270 keys.
	store.scopeCalls, store.batchHitCalls = 0, 0
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(150*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 1 || len(host.delivered[0].keys) != 270 {
		t.Fatalf("expected 1 delivery with 270 keys, got %d deliveries (keys=%d)", len(host.delivered), len(host.delivered[0].keys))
	}
	if store.scopeCalls != 2 || store.batchHitCalls != 1 {
		t.Fatalf("t=150s redundant queries: scopeCalls=%d batchHitCalls=%d", store.scopeCalls, store.batchHitCalls)
	}
}

func TestDispatchTrailingDebounceDoesNotSilentlyCompleteUnbatchedEventInSameSweep(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	chatARef := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "chat_late"}}
	watch := w.ExternalWatch{
		ID:     "w_late",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	// e1 is ready and due at t=100s; e2 is in readyBatch at t=100s (received at t=80s) but hidden from the initial
	// scope snapshot (simulating concurrent arrival or an unbatched row not in the flushed set).
	store.add(w.ExternalInboxEvent{Key: "e1", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "first", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	store.add(w.ExternalInboxEvent{Key: "e2", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Bob"}, Body: "unbatched late", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(80*time.Second))
	store.hideInScope["e2"] = true

	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(100*time.Second)); err != nil {
		t.Fatal(err)
	}
	// e1 flushed, while unbatched e2 MUST NOT be skipped or marked completed — it must be deferred to 80+90=170s!
	if len(host.delivered) != 1 || !slices.Equal(host.delivered[0].keys, []string{"e1"}) {
		t.Fatalf("unexpected first flush: %+v", host.delivered)
	}
	if !store.rows["e1"].completed {
		t.Fatal("e1 should be completed")
	}
	if store.rows["e2"].completed || !store.rows["e2"].readyAt.Equal(t0.Add(170*time.Second)) {
		t.Fatalf("unbatched e2 was silently dropped or mis-scheduled: completed=%v readyAt=%v", store.rows["e2"].completed, store.rows["e2"].readyAt)
	}

	// At t=170s, e2 flushes cleanly on its own.
	delete(store.hideInScope, "e2")
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(170*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 2 || !slices.Equal(host.delivered[1].keys, []string{"e2"}) || !store.rows["e2"].completed {
		t.Fatalf("e2 failed to flush at t=170s: delivered=%+v completed=%v", host.delivered, store.rows["e2"].completed)
	}
}

func TestDispatchTrailingDebounceMultiRoundSameChatWithUnmatchedMixedAndTruncatedFailClosed(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	chatARef := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "chat_rounds"}}
	watch := w.ExternalWatch{
		ID:     "w_rounds",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 17, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	// Round 1: m1 (t=0), m2 (t=30s), unmatched (t=50s) -> unmatched must NOT extend deadline beyond 120s.
	store.add(w.ExternalInboxEvent{Key: "r1_m1", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "r1-1", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	store.add(w.ExternalInboxEvent{Key: "r1_m2", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Bob"}, Body: "r1-2", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(30*time.Second))
	store.add(w.ExternalInboxEvent{Key: "r1_unmatched", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Zed"}, Body: "no tag", WatchOnly: true}, t0.Add(50*time.Second))
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(50*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 0 {
		t.Fatalf("round 1 flushed early at t=50s: %+v", host.delivered)
	}
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(120*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 1 || !slices.Equal(host.delivered[0].keys, []string{"r1_m1", "r1_m2"}) {
		t.Fatalf("round 1 delivery mismatch: %+v", host.delivered)
	}

	// Round 2 in same chat: m3 (t=200s), unmatched (t=240s), m4 (t=250s) -> flushes [r2_m3, r2_m4] at t=340s.
	store.add(w.ExternalInboxEvent{Key: "r2_m3", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "r2-1", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(200*time.Second))
	store.add(w.ExternalInboxEvent{Key: "r2_unmatched", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Zed"}, Body: "no tag 2", WatchOnly: true}, t0.Add(240*time.Second))
	store.add(w.ExternalInboxEvent{Key: "r2_m4", InboxID: "i1", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Carol"}, Body: "r2-2", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0.Add(250*time.Second))
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(290*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 1 {
		t.Fatalf("round 2 flushed early at t=290s: %+v", host.delivered)
	}
	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(340*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 2 || !slices.Equal(host.delivered[1].keys, []string{"r2_m3", "r2_m4"}) {
		t.Fatalf("round 2 delivery mismatch: %+v", host.delivered)
	}

	// Truncated scope (> debounceScopeMaxPages * debounceScopePageSize) fails safe without delivering or completing.
	origPage, origMax := debounceScopePageSize, debounceScopeMaxPages
	debounceScopePageSize, debounceScopeMaxPages = 2, 1
	defer func() { debounceScopePageSize, debounceScopeMaxPages = origPage, origMax }()
	truncStore := newDebounceTestStore()
	truncHost := &debounceTestHost{store: truncStore, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	for i := 1; i <= 3; i++ {
		truncStore.add(w.ExternalInboxEvent{Key: fmt.Sprintf("tr_%d", i), InboxID: "i_tr", Ref: chatARef, Path: []w.ExternalRef{chatARef, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "overflow", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	}
	if err := DispatchExternalInbox(t.Context(), truncHost, truncStore, &pace, nil, t0.Add(120*time.Second)); err == nil {
		t.Fatal("expected incomplete-scope error when pending rows exceed bounded page scan")
	}
	if len(truncHost.delivered) != 0 || truncStore.rows["tr_1"].completed {
		t.Fatalf("truncated scope delivered or completed prematurely: delivered=%d completed=%v", len(truncHost.delivered), truncStore.rows["tr_1"].completed)
	}
}

func TestDispatchTrailingDebounceSkipsIneligibleNonWatchOnlyCandidates(t *testing.T) {
	providerRef := w.ExternalRef{Provider: "lark"}
	chatRef := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g_scoped"}}
	watch := w.ExternalWatch{
		ID:     "w_scoped_90s",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 18, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	// e1 is WatchOnly and due at t=90s; e2 is a non-WatchOnly untriaged digest event at t=60s (readyAt=600s).
	store.add(w.ExternalInboxEvent{Key: "e1", InboxID: "i1", Ref: chatRef, Path: []w.ExternalRef{chatRef, providerRef}, Kind: "group", Senders: []string{"Alice"}, Body: "watch-only msg", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: true}, t0)
	store.rows["e2"] = &debounceRow{
		work: w.ExternalInboxWork{
			ExternalInboxEvent: w.ExternalInboxEvent{Key: "e2", InboxID: "i2", Ref: chatRef, Path: []w.ExternalRef{chatRef, providerRef}, Kind: "group", Senders: []string{"Bob"}, Body: "untriaged digest msg", Tags: map[string][]string{"feed_group": {"listen"}}, WatchOnly: false},
			ReceivedAt:         t0.Add(60 * time.Second),
		},
		readyAt: t0.Add(600 * time.Second),
	}

	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(host.delivered) != 1 || !slices.Equal(host.delivered[0].keys, []string{"e1"}) {
		t.Fatalf("untriaged non-WatchOnly event leaked into debounced batch: %+v", host.delivered)
	}
}

func TestDispatchTrailingDebounceUsesEffectiveInboxScopeWhenContainerCleared(t *testing.T) {
	origPage, origMax := debounceScopePageSize, debounceScopeMaxPages
	debounceScopePageSize, debounceScopeMaxPages = 2, 1
	defer func() { debounceScopePageSize, debounceScopeMaxPages = origPage, origMax }()

	providerRef := w.ExternalRef{Provider: "mail", Channel: "acct1"}
	watch := w.ExternalWatch{
		ID:     "w_mail_debounce",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			ExternalRef:     providerRef,
			OnMatch:         w.ExternalWatchActionNotify,
			DebounceSeconds: 60,
		},
	}
	store := newDebounceTestStore()
	host := &debounceTestHost{store: store, watches: []w.ExternalWatch{watch}, settled: map[string]bool{}}
	t0 := time.Date(2027, 1, 1, 19, 0, 0, 0, time.UTC)
	var pace triagepace.Book

	// Message-ID mail events have Ref.Container cleared; other threads in the same account must not consume
	// the bounded page budget of mail_thread_target.
	for i := 1; i <= 5; i++ {
		ev := w.ExternalInboxEvent{
			Key:       fmt.Sprintf("other_mail_%d", i),
			InboxID:   w.ExternalInboxItemID(fmt.Sprintf("mail_thread_other_%d", i)),
			Ref:       providerRef,
			Path:      []w.ExternalRef{providerRef},
			Kind:      "email",
			Senders:   []string{"other@example.com"},
			Body:      "unrelated mail",
			WatchOnly: true,
		}
		store.rows[ev.Key] = &debounceRow{
			work:    w.ExternalInboxWork{ExternalInboxEvent: ev, ReceivedAt: t0},
			readyAt: t0.Add(300 * time.Second),
		}
	}
	store.add(w.ExternalInboxEvent{Key: "target_1", InboxID: "mail_thread_target", Ref: providerRef, Path: []w.ExternalRef{providerRef}, Kind: "email", Senders: []string{"alice@example.com"}, Body: "mail 1", WatchOnly: true}, t0)
	store.add(w.ExternalInboxEvent{Key: "target_2", InboxID: "mail_thread_target", Ref: providerRef, Path: []w.ExternalRef{providerRef}, Kind: "email", Senders: []string{"bob@example.com"}, Body: "mail 2", WatchOnly: true}, t0.Add(20*time.Second))

	if err := DispatchExternalInbox(t.Context(), host, store, &pace, nil, t0.Add(80*time.Second)); err != nil {
		t.Fatalf("effective inbox scope should not hit global page cap: %v", err)
	}
	if len(host.delivered) != 1 || !slices.Equal(host.delivered[0].keys, []string{"target_1", "target_2"}) {
		t.Fatalf("unexpected mail thread delivery: %+v", host.delivered)
	}
}
