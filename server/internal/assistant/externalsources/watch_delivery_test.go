package externalsources

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

type fakeBatchDeliveryStore struct {
	mu          sync.Mutex
	watches     map[w.ExternalWatchID]w.ExternalWatch
	hits        map[string]bool
	preClaimHit string
}

func newFakeBatchDeliveryStore(watches ...w.ExternalWatch) *fakeBatchDeliveryStore {
	s := &fakeBatchDeliveryStore{
		watches: map[w.ExternalWatchID]w.ExternalWatch{},
		hits:    map[string]bool{},
	}
	for _, watch := range watches {
		s.watches[watch.ID] = watch
	}
	return s
}

func (f *fakeBatchDeliveryStore) HasExternalWatchHit(_ context.Context, id w.ExternalWatchID, key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[string(id)+"\x00"+key], nil
}

func (f *fakeBatchDeliveryStore) ExistingExternalWatchHits(_ context.Context, id w.ExternalWatchID, keys []string) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]bool{}
	for _, k := range keys {
		if f.hits[string(id)+"\x00"+k] {
			out[k] = true
		}
	}
	return out, nil
}

func (f *fakeBatchDeliveryStore) ClaimExternalWatchHit(_ context.Context, id w.ExternalWatchID, key string, now time.Time) (w.ExternalWatch, bool, error) {
	claimed, _, ok, err := f.ClaimExternalWatchBatchHits(context.Background(), id, []string{key}, now)
	return claimed, ok, err
}

func (f *fakeBatchDeliveryStore) ReleaseExternalWatchHit(_ context.Context, id w.ExternalWatchID, key string, now time.Time) error {
	return f.ReleaseExternalWatchBatchHits(context.Background(), id, []string{key}, now)
}

func (f *fakeBatchDeliveryStore) ClaimExternalWatchBatchHits(_ context.Context, id w.ExternalWatchID, keys []string, now time.Time) (w.ExternalWatch, []string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.preClaimHit != "" {
		f.hits[string(id)+"\x00"+f.preClaimHit] = true
		f.preClaimHit = ""
	}
	cur, ok := f.watches[id]
	if !ok || cur.Status != w.ExternalWatchActive {
		return w.ExternalWatch{}, nil, false, nil
	}
	if WatchInCooldown(cur, now) {
		return cur, nil, false, nil
	}
	var claimed []string
	for _, k := range keys {
		ck := string(id) + "\x00" + k
		if f.hits[ck] {
			continue
		}
		f.hits[ck] = true
		claimed = append(claimed, k)
	}
	if len(claimed) == 0 {
		return cur, nil, false, nil
	}
	cur.TriggerCount++
	cur.LastTriggeredAt = now.UTC()
	if cur.OneShot {
		cur.Status = w.ExternalWatchCompleted
	}
	f.watches[id] = cur
	return cur, claimed, true, nil
}

func (f *fakeBatchDeliveryStore) ReleaseExternalWatchBatchHits(_ context.Context, id w.ExternalWatchID, keys []string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.watches[id]
	if !ok {
		return nil
	}
	removed := 0
	for _, k := range keys {
		ck := string(id) + "\x00" + k
		if f.hits[ck] {
			delete(f.hits, ck)
			removed++
		}
	}
	if removed == 0 {
		return nil
	}
	if cur.TriggerCount > 0 {
		cur.TriggerCount--
	}
	cur.LastTriggeredAt = time.Time{}
	cur.UpdatedAt = now.UTC()
	f.watches[id] = cur
	return nil
}

func testCoalesceBatch(items []w.ExternalInboxWork) (w.ExternalInboxWork, []string) {
	keys := make([]string, 0, len(items))
	lines := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, it.Key)
		lines = append(lines, it.Body+" ("+it.URL+")")
	}
	merged := items[len(items)-1]
	merged.Key = "batch:" + strings.Join(keys, ",")
	merged.Summary = strings.Join(lines, "\n")
	merged.Body = merged.Summary
	merged.Payload = merged.Summary
	return merged, keys
}

func TestDeliverWatchBatchClaimsAtomicallyRollsBackAndDedupes(t *testing.T) {
	h := newWatchHost(t, newWatchFakeStore())
	c := New(h)
	ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g_listen_1"}}
	watch := w.ExternalWatch{
		ID:     "watch_batch_1",
		Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{
			Title:           "Listen triage",
			ExternalRef:     w.ExternalRef{Provider: "lark"},
			PreFilter:       w.ExternalPreFilter{Kinds: []string{"group"}, Tags: map[string][]string{"feed_group": {"listen"}}},
			OnMatch:         w.ExternalWatchActionWake,
			TargetMachineID: "server",
			TargetSessionID: "triage-sess",
			DebounceSeconds: 90,
		},
	}
	st := newFakeBatchDeliveryStore(watch)
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	batch := []w.ExternalInboxWork{
		{ExternalInboxEvent: w.ExternalInboxEvent{Key: "k1", Ref: ref, Kind: "group", Senders: []string{"Alice"}, Body: "first msg", URL: "https://example.feishu.cn/1"}, ReceivedAt: t0},
		{ExternalInboxEvent: w.ExternalInboxEvent{Key: "k2", Ref: ref, Kind: "group", Senders: []string{"Bob"}, Body: "second msg", URL: "https://example.feishu.cn/2"}, ReceivedAt: t0.Add(30 * time.Second)},
	}

	var delivered []w.ExternalInboxWork
	failFirst := true
	deliverFn := func(_ context.Context, _ w.ExternalWatch, work w.ExternalInboxWork, _ time.Time) error {
		if failFirst {
			failFirst = false
			return errors.New("offline")
		}
		delivered = append(delivered, work)
		return nil
	}

	if err := c.DeliverWatchBatch(t.Context(), st, t0.Add(120*time.Second), watch, batch, testCoalesceBatch, nil, deliverFn); err == nil {
		t.Fatal("expected first delivery to fail")
	}
	if st.watches[watch.ID].TriggerCount != 0 || st.hits[string(watch.ID)+"\x00k1"] || st.hits[string(watch.ID)+"\x00k2"] {
		t.Fatalf("rollback incomplete: watch=%+v hits=%+v", st.watches[watch.ID], st.hits)
	}

	if err := c.DeliverWatchBatch(t.Context(), st, t0.Add(125*time.Second), watch, batch, testCoalesceBatch, nil, deliverFn); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if st.watches[watch.ID].TriggerCount != 1 || !st.hits[string(watch.ID)+"\x00k1"] || !st.hits[string(watch.ID)+"\x00k2"] {
		t.Fatalf("claim state unexpected: watch=%+v hits=%+v", st.watches[watch.ID], st.hits)
	}
	if len(delivered) != 1 {
		t.Fatalf("delivered=%d, want 1", len(delivered))
	}
	for _, want := range []string{"first msg", "second msg", "https://example.feishu.cn/1", "https://example.feishu.cn/2"} {
		if !strings.Contains(delivered[0].Summary, want) {
			t.Errorf("delivered summary missing %q:\n%s", want, delivered[0].Summary)
		}
	}

	if err := c.DeliverWatchBatch(t.Context(), st, t0.Add(150*time.Second), st.watches[watch.ID], batch, testCoalesceBatch, nil, deliverFn); err != nil {
		t.Fatalf("replay error: %v", err)
	}
	if len(delivered) != 1 || st.watches[watch.ID].TriggerCount != 1 {
		t.Fatalf("duplicate delivery on replay: delivered=%d triggers=%d", len(delivered), st.watches[watch.ID].TriggerCount)
	}
}

func TestDeliverWatchBatchRespectsCooldownRunIfAndPartialClaim(t *testing.T) {
	h := newWatchHost(t, newWatchFakeStore())
	c := New(h)
	ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "g_listen_1"}}
	t0 := time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC)
	watch := w.ExternalWatch{
		ID:              "watch_batch_gate",
		Status:          w.ExternalWatchActive,
		LastTriggeredAt: t0.Add(-30 * time.Second),
		ExternalWatchInput: w.ExternalWatchInput{
			Title:           "Gated listen",
			ExternalRef:     w.ExternalRef{Provider: "lark"},
			OnMatch:         w.ExternalWatchActionWake,
			DebounceSeconds: 90,
			CooldownSeconds: 120,
		},
	}
	st := newFakeBatchDeliveryStore(watch)
	batch := []w.ExternalInboxWork{
		{ExternalInboxEvent: w.ExternalInboxEvent{Key: "k1", Ref: ref, Kind: "group", Body: "older"}, ReceivedAt: t0},
		{ExternalInboxEvent: w.ExternalInboxEvent{Key: "k2", Ref: ref, Kind: "group", Body: "newer"}, ReceivedAt: t0.Add(10 * time.Second)},
	}

	var delivered []w.ExternalInboxWork
	deliverFn := func(_ context.Context, _ w.ExternalWatch, work w.ExternalInboxWork, _ time.Time) error {
		delivered = append(delivered, work)
		return nil
	}
	gateOK := false
	gateFn := func(_ context.Context, _ w.ExternalWatch, _ string, _ func(context.Context, w.ExternalWatchID, string) (bool, error)) (bool, error) {
		return gateOK, nil
	}

	// 1) Active cooldown suppresses silently.
	if err := c.DeliverWatchBatch(t.Context(), st, t0, watch, batch, testCoalesceBatch, gateFn, deliverFn); err != nil {
		t.Fatalf("cooldown error: %v", err)
	}
	if len(delivered) != 0 || len(st.hits) != 0 {
		t.Fatalf("cooldown violated: delivered=%d hits=%v", len(delivered), st.hits)
	}

	// 2) After cooldown, run_if gate skip suppresses without claiming.
	if err := c.DeliverWatchBatch(t.Context(), st, t0.Add(150*time.Second), watch, batch, testCoalesceBatch, gateFn, deliverFn); err != nil {
		t.Fatalf("gate skip error: %v", err)
	}
	if len(delivered) != 0 || len(st.hits) != 0 {
		t.Fatalf("gate violated: delivered=%d hits=%v", len(delivered), st.hits)
	}

	// 3) Simulate concurrent claim of k1 right before ClaimExternalWatchBatchHits: only k2 is coalesced and delivered.
	gateOK = true
	st.preClaimHit = "k1"
	if err := c.DeliverWatchBatch(t.Context(), st, t0.Add(160*time.Second), watch, batch, testCoalesceBatch, gateFn, deliverFn); err != nil {
		t.Fatalf("partial claim delivery failed: %v", err)
	}
	if len(delivered) != 1 {
		t.Fatalf("delivered=%d, want 1", len(delivered))
	}
	if strings.Contains(delivered[0].Summary, "older") || !strings.Contains(delivered[0].Summary, "newer") {
		t.Fatalf("partial claim leaked already-claimed event: %q", delivered[0].Summary)
	}
	if !slices.Equal([]string{delivered[0].Key}, []string{"batch:k2"}) {
		t.Fatalf("unexpected coalesced key after partial claim: %q", delivered[0].Key)
	}
}
