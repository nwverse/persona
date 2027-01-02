package searchindex

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestForgetRefusalsLeavesTransientRetries(t *testing.T) {
	c := &Component{}
	c.search.init()
	now := time.Now()
	permanent := searchKey{machine: "server", session: "retired"}
	transient := searchKey{machine: "server", session: "offline"}
	c.search.refusal[permanent] = searchRefusal{Version: 1, Key: "retired"}
	c.search.retry[transient] = now.Add(time.Minute)

	c.ForgetRefusals()

	if _, ok := c.search.refusal[permanent]; ok {
		t.Fatal("structural invalidation left the refusal state")
	}
	if _, ok := c.search.retry[transient]; !ok {
		t.Fatal("structural invalidation cleared an unrelated transient retry")
	}
}

// A machine another manager owns stays refused however its conversations change and through logical changes: only a
// machine that is this manager's now ends its wait.
func TestOwnershipRefusalWaitsForTheMachineToBeOurs(t *testing.T) {
	c := &Component{}
	c.search.init()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	moved := searchKey{machine: "laptop", session: "chat"}
	still := searchKey{machine: "desk", session: "chat"}
	retired := searchKey{machine: "server", session: "retired"}
	offline := searchKey{machine: "server", session: "offline"}
	for _, k := range []searchKey{moved, still} {
		c.search.refusal[k] = searchRefusal{Version: 7, Key: devicewire.RefusalOtherManager}
	}
	c.search.refusal[retired] = searchRefusal{Version: 1, Key: "retired"}
	c.search.retry[offline] = now.Add(time.Minute)

	c.ForgetRefusals() // a logical change
	if _, ok := c.search.refusal[moved]; !ok {
		t.Fatal("a logical change dropped a refusal about another manager's machine")
	}
	if _, ok := c.search.refusal[retired]; ok {
		t.Fatal("a logical change kept a retired segment's refusal")
	}

	var asked []string
	c.RetryOwnershipRefusals(func(machine string) bool {
		asked = append(asked, machine)
		return machine == "laptop"
	})
	if len(asked) != 2 {
		t.Fatalf("asked about %v, want the two refused machines", asked)
	}
	if _, blocked := c.search.refusal[moved]; blocked {
		t.Fatal("a machine that is ours now still waits")
	}
	if _, blocked := c.search.refusal[still]; !blocked {
		t.Fatal("a machine still another manager's stopped waiting")
	}
	if _, ok := c.search.retry[offline]; !ok {
		t.Fatal("an offline machine's wait ended")
	}
}

func TestSearchFetchPassesBackfillLimitAndLazyImages(t *testing.T) {
	base := platformtest.NewBase(t)
	var gotMethod string
	var gotParams map[string]any
	base.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		gotMethod = method
		if m, ok := params.(map[string]any); ok {
			gotParams = m
		}
		return searchPage{}, nil
	})
	c := newTestComponent(&fakeHost{FakeBase: base})
	if _, err := c.searchFetch(context.Background(), "m1", "s1", 42); err != nil {
		t.Fatalf("searchFetch failed: %v", err)
	}
	if gotMethod != assistantwire.DeviceSessionItems {
		t.Fatalf("method = %q, want %q", gotMethod, assistantwire.DeviceSessionItems)
	}
	limit, _ := gotParams["limit"].(int)
	if limit < 200 || limit != searchPageLimit {
		t.Fatalf("limit = %v, want %d (>= 200 for backfill classification)", gotParams["limit"], searchPageLimit)
	}
	if gotParams["after_seq"] != 42 || gotParams["lazy_images"] != true {
		t.Fatalf("params = %#v, want after_seq=42 and lazy_images=true", gotParams)
	}
}

func TestSearchSweepTreatsMissingMachineAsPermanentBackoff(t *testing.T) {
	base := platformtest.NewBase(t)
	base.SetDevices(assistantwire.Device{ID: "server", Online: true})
	var inventoryCalls int
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			inventoryCalls++
			return map[string]any{
				"devices":  []assistantwire.Device{{ID: "server", Online: true}},
				"complete": true,
				"others":   []string{"pending-box"},
			}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	var calls int
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{
			{
				SessionID: "old-chat-1",
				MachineID: "deleted-box",
				UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "old-chat-2",
				MachineID: "deleted-box",
				UpdatedAt: time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "pending-chat",
				MachineID: "pending-box",
				UpdatedAt: time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "known-chat",
				MachineID: "server",
				UpdatedAt: time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC),
			},
		},
	}
	c := newTestComponent(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, machine, _ string, _ int) (searchPage, error) {
		calls++
		return searchPage{}, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, machine)
	}
	c.searchSweep(context.Background())
	if calls != 4 {
		t.Fatalf("calls = %d, want 4", calls)
	}
	if inventoryCalls != 1 {
		t.Fatalf("inventoryCalls = %d, want 1 (memoized per sweep)", inventoryCalls)
	}
	for _, sid := range []string{"old-chat-1", "old-chat-2"} {
		k := searchKey{machine: "deleted-box", session: sid}
		c.search.mu.Lock()
		r, ok := c.search.refusal[k]
		_, scheduled := c.search.retry[k]
		c.search.mu.Unlock()
		if !ok || r.Key != assistantwire.CodeNoDevice || scheduled {
			t.Fatalf("%s: expected no_device without a deadline, got refusal=%+v scheduled=%v ok=%v", sid, r, scheduled, ok)
		}
	}
	for _, k := range []searchKey{
		{machine: "pending-box", session: "pending-chat"},
		{machine: "server", session: "known-chat"},
	} {
		c.search.mu.Lock()
		_, refused := c.search.refusal[k]
		retryAt := c.search.retry[k]
		c.search.mu.Unlock()
		if refused {
			t.Fatalf("%+v: expected transient retry, got permanent refusal", k)
		}
		if d := time.Until(retryAt); d <= 0 || d > searchRetryAfter+time.Second {
			t.Fatalf("%+v: retry wait = %s, want <= %s", k, d, searchRetryAfter)
		}
	}

	// Re-adding a previously removed machine wakes its wait immediately on ownership refresh.
	c.RetryOwnershipRefusals(func(machine string) bool { return machine == "deleted-box" })
	c.search.mu.Lock()
	_, blocked := c.search.refusal[searchKey{machine: "deleted-box", session: "old-chat-1"}]
	c.search.mu.Unlock()
	if blocked {
		t.Fatal("re-added machine still waited after RetryOwnershipRefusals")
	}
}

func TestSearchSweepKeepsBareNoDeviceTransientWhenInventoryIncomplete(t *testing.T) {
	base := platformtest.NewBase(t)
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  []assistantwire.Device{},
				"complete": false,
				"others":   []string{},
			}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{{
			SessionID: "warming-chat",
			MachineID: "new-box",
			UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		}},
	}
	c := newTestComponent(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, machine, _ string, _ int) (searchPage, error) {
		return searchPage{}, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, machine)
	}
	c.searchSweep(context.Background())
	k := searchKey{machine: "new-box", session: "warming-chat"}
	c.search.mu.Lock()
	_, refused := c.search.refusal[k]
	retryAt := c.search.retry[k]
	c.search.mu.Unlock()
	if refused {
		t.Fatal("incomplete inventory turned bare no_device into permanent refusal")
	}
	if d := time.Until(retryAt); d <= 0 || d > searchRetryAfter+time.Second {
		t.Fatalf("retry wait = %s, want transient <= %s", d, searchRetryAfter)
	}
}

func TestSearchSweepPreservesOtherManagerRefusalWithoutInventoryCall(t *testing.T) {
	base := platformtest.NewBase(t)
	var inventoryCalls int
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			inventoryCalls++
			return map[string]any{"devices": []assistantwire.Device{}, "complete": true, "others": []string{}}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{{
			SessionID: "shared-chat",
			MachineID: "peer-box",
			UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		}},
	}
	c := newTestComponent(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, _, _ string, _ int) (searchPage, error) {
		return searchPage{}, fmt.Errorf("read: %w", otherManagersMachine{})
	}
	c.searchSweep(context.Background())
	if inventoryCalls != 0 {
		t.Fatalf("inventoryCalls = %d, want 0 for explicit other-manager refusal", inventoryCalls)
	}
	k := searchKey{machine: "peer-box", session: "shared-chat"}
	c.search.mu.Lock()
	r, ok := c.search.refusal[k]
	c.search.mu.Unlock()
	if !ok || r.Key != devicewire.RefusalOtherManager {
		t.Fatalf("refusal = %+v (ok=%v), want key %q", r, ok, devicewire.RefusalOtherManager)
	}
}

func TestSearchRefusalSurvivesRestartUntilVersionChanges(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip")
	ctx := t.Context()
	now := time.Now()
	c.search.now = func() time.Time { return now }
	feed.items["trip"] = longConversation(1, "weekend")
	feed.fail = &rpc.Error{Code: "private_segment"}
	c.searchSweep(ctx)
	for _, gap := range []time.Duration{5 * time.Minute, 80 * time.Minute, 24 * time.Hour} {
		now = now.Add(gap)
		c.searchSweep(ctx)
	}
	c = newTestComponent(h)
	c.UseIndexFakes(feed.fetch, st)
	c.searchSweep(ctx)
	if got := feed.attemptCount("trip"); got != 1 || len(h.Logs()) != 0 {
		t.Fatalf("unchanged refusal: attempts=%d logs=%v", got, h.Logs())
	}
	h.list[0].Rev++
	c.searchSweep(ctx)
	if cur, ok := st.cursor(true, "trip"); !ok || cur.AfterSeq != 1 || feed.attemptCount("trip") != 2 {
		t.Fatalf("changed conversation: cursor=%+v attempts=%d", cur, feed.attemptCount("trip"))
	}
}

func TestSearchRefusalRechecksOnlyChangedOwner(t *testing.T) {
	_, h, feed, st := indexRig(t, "trip")
	owners := map[[2]string]*db.LogicalConversation{
		{"server", "trip"}: {MachineID: "server", SessionID: "parent", Epoch: 1},
	}
	cached := func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) { return nil, owners }
	aliases := func(machine string) []string { return []string{machine} }
	c := newTestComponentWithOwners(h, cached, aliases)
	c.UseIndexFakes(feed.fetch, st)
	feed.items["trip"] = longConversation(1, "weekend")
	c.searchSweep(t.Context())
	h.list[0].Rev++
	feed.fail = &rpc.Error{Code: "private_segment"}
	c.searchSweep(t.Context())
	before := feed.attemptCount("trip")
	c = newTestComponentWithOwners(h, cached, aliases)
	c.UseIndexFakes(feed.fetch, st)
	c.searchSweep(t.Context())
	c.ForgetRefusals()
	c.searchSweep(t.Context())
	if feed.attemptCount("trip") != before {
		t.Fatal("restart or unrelated logical change retried a refused cursor")
	}
	delete(owners, [2]string{"server", "trip"})
	c.ForgetRefusals()
	feed.items["trip"] = longConversation(2, "weekend")
	c.searchSweep(t.Context())
	if cur, ok := st.cursor(true, "trip"); !ok || cur.AfterSeq != 2 {
		t.Fatalf("unbound segment did not resume: %+v", cur)
	}
}

func TestSearchRefusalDoesNotBlockRebuild(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "other")
	feed.items["trip"] = longConversation(1, "trip")
	feed.items["other"] = longConversation(1, "other")
	c.searchSweep(t.Context())
	feed.items["other"] = longConversation(2, "other")
	refused := 0
	c.UseIndexFakes(func(ctx context.Context, machine, session string, after int) (searchPage, error) {
		if session == "trip" {
			refused++
			return searchPage{}, &rpc.Error{Code: "retired"}
		}
		return feed.fetch(ctx, machine, session, after)
	}, nil)
	st.RequestResetAt(time.Now())
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(c.search.fetch, st)
	restarted.searchSweep(t.Context())
	if refused != 1 || len(st.rows(true, "trip")) != 1 || len(st.rows(true, "other")) != 2 {
		t.Fatalf("refusals=%d trip=%v other=%v", refused, st.rows(true, "trip"), st.rows(true, "other"))
	}

	// Removing the live cursor invalidates the saved refusal even at the same version.
	if err := st.DropSearchConversation(t.Context(), "server", "trip"); err != nil {
		t.Fatal(err)
	}
	restarted = newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(t.Context())
	if len(st.rows(true, "trip")) != 1 {
		t.Fatal("changed cursor did not resume indexing")
	}
}

func TestSearchMissingTranscriptWithoutCursorSurvivesRestart(t *testing.T) {
	c, h, feed, st := indexRig(t, "ghost")
	ctx := t.Context()
	feed.missing["ghost"] = true
	c.searchSweep(ctx)
	if got := feed.attemptCount("ghost"); got != 1 {
		t.Fatalf("first sweep attempts = %d, want 1", got)
	}
	if _, hasCur := c.IndexCursorOf("server", "ghost"); hasCur {
		t.Fatal("missing transcript without DB rows installed an in-memory cursor")
	}
	if ans := c.AnswerQuery(ctx, ""); ans.Partial || ans.Indexed.Done != 1 || ans.Indexed.Total != 1 {
		t.Fatalf("progress before restart: partial=%v indexed=%+v, want done=1/1", ans.Partial, ans.Indexed)
	}

	// Across restart: zero re-reads, no synthetic cursor, progress stays complete.
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	restarted.searchSweep(ctx)
	if got := feed.attemptCount("ghost"); got != 1 || len(h.Logs()) != 0 {
		t.Fatalf("after restart without version change: attempts=%d logs=%v", got, h.Logs())
	}
	if _, hasCur := restarted.IndexCursorOf("server", "ghost"); hasCur {
		t.Fatal("restarted missing transcript installed a synthetic cursor")
	}
	if ans := restarted.AnswerQuery(ctx, ""); ans.Partial || ans.Indexed.Done != 1 || ans.Indexed.Total != 1 {
		t.Fatalf("progress after restart: partial=%v indexed=%+v, want done=1/1", ans.Partial, ans.Indexed)
	}

	// Version change (Rev) clears the missing record and re-reads; once transcript returns, it indexes and clears DB snapshot.
	feed.missing["ghost"] = false
	feed.history["ghost"] = "h1"
	feed.items["ghost"] = longConversation(1, "restored")
	h.list[0].Rev++
	restarted.searchSweep(ctx)
	if cur, ok := st.cursor(true, "ghost"); !ok || cur.AfterSeq != 1 || feed.attemptCount("ghost") != 2 {
		t.Fatalf("after Rev change: cursor=%+v ok=%v attempts=%d", cur, ok, feed.attemptCount("ghost"))
	}
	var snap refusalSnapshot
	if ok, err := h.Store().Setting(ctx, refusalSetting, &snap); err != nil || !ok {
		t.Fatalf("read snapshot: ok=%v err=%v", ok, err)
	}
	if len(snap.Missing) != 0 {
		t.Fatalf("persisted missing not cleared after successful read: %+v", snap.Missing)
	}
}

func TestSearchMissingTranscriptWithCursorSurvivesRestartAndInvalidatesOnChange(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip")
	ctx := t.Context()
	feed.history["trip"] = "h1"
	feed.items["trip"] = longConversation(2, "weekend")
	c.searchSweep(ctx)
	if cur, ok := st.cursor(true, "trip"); !ok || cur.AfterSeq != 2 {
		t.Fatalf("initial index: cursor=%+v ok=%v", cur, ok)
	}

	// Transcript disappears on disk while version advances.
	feed.missing["trip"] = true
	h.list[0].Rev++
	c.searchSweep(ctx)
	before := feed.attemptCount("trip")

	// Restart: live cursor matches persisted (h1, 2) and version matches -> zero re-reads.
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if got := feed.attemptCount("trip"); got != before {
		t.Fatalf("restarted cursor-backed missing chat re-read: %d -> %d", before, got)
	}

	// Removing the DB cursor invalidates the persisted missing record even at the same version.
	if err := st.DropSearchConversation(ctx, "server", "trip"); err != nil {
		t.Fatal(err)
	}
	feed.missing["trip"] = false
	restarted = newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if cur, ok := st.cursor(true, "trip"); !ok || cur.AfterSeq != 2 || feed.attemptCount("trip") != before+1 {
		t.Fatalf("after cursor removal: cursor=%+v ok=%v attempts=%d (want %d)", cur, ok, feed.attemptCount("trip"), before+1)
	}

	// UpdatedAt change (when Rev == 0, searchVersion uses UpdatedAt.UnixNano) invalidates persisted missing across restart.
	h.list[0].Rev = 0
	feed.missing["trip"] = true
	h.list[0].UpdatedAt = h.list[0].UpdatedAt.Add(time.Minute)
	restarted.searchSweep(ctx)
	before = feed.attemptCount("trip")

	restarted = newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if got := feed.attemptCount("trip"); got != before {
		t.Fatalf("unchanged UpdatedAt re-read after restart: %d -> %d", before, got)
	}
	feed.missing["trip"] = false
	feed.items["trip"] = longConversation(3, "weekend")
	h.list[0].UpdatedAt = h.list[0].UpdatedAt.Add(time.Minute)
	restarted.searchSweep(ctx)
	if cur, ok := st.cursor(true, "trip"); !ok || cur.AfterSeq != 3 || feed.attemptCount("trip") != before+1 {
		t.Fatalf("after UpdatedAt change: cursor=%+v ok=%v attempts=%d", cur, ok, feed.attemptCount("trip"))
	}
}

func TestSearchMissingTranscriptClearedByDropAndReset(t *testing.T) {
	c, h, feed, st := indexRig(t, "ghost", "other")
	ctx := t.Context()
	feed.missing["ghost"] = true
	feed.items["other"] = longConversation(1, "other")
	c.searchSweep(ctx)

	// Drop clears persisted missing immediately so a restart does not resurrect it.
	if err := c.Drop(ctx, "server", "ghost"); err != nil {
		t.Fatal(err)
	}
	var snap refusalSnapshot
	if ok, err := h.Store().Setting(ctx, refusalSetting, &snap); err != nil || !ok {
		t.Fatalf("read snapshot after Drop: ok=%v err=%v", ok, err)
	}
	if len(snap.Missing["server"]) != 0 {
		t.Fatalf("Drop left missing entry persisted: %+v", snap.Missing)
	}

	// Re-record missing, then bump SearchReset (legacy store path): persisted missing from old reset is discarded.
	c.searchSweep(ctx)
	if got := feed.attemptCount("ghost"); got != 2 {
		t.Fatalf("attempts after re-sweep = %d, want 2", got)
	}
	st.RequestResetAt(time.Now())
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if got := feed.attemptCount("ghost"); got != 3 {
		t.Fatalf("SearchReset did not re-check missing chat: attempts=%d, want 3", got)
	}
}

func TestSearchMissingTranscriptStagedRebuildSurvivesRestart(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "missing")
	ctx := t.Context()
	feed.history["trip"] = "h1"
	feed.history["missing"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "oldtrip")}
	feed.items["missing"] = []proto.Item{tmsg(1, "user", "preservedlive")}
	runSweeps(t, c, func() bool {
		_, ok1 := st.cursor(true, "trip")
		_, ok2 := st.cursor(true, "missing")
		return ok1 && ok2
	})

	feed.mu.Lock()
	feed.history["trip"] = "h2"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "newtrip")}
	feed.missing["missing"] = true
	feed.mu.Unlock()
	st.RequestResetAt(time.Now())
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	before := feed.attemptCount("missing")

	// Restart after swap: missing's preserved live index is intact and its persisted missing entry matches the reloaded live cursor -> zero re-reads.
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if got := feed.attemptCount("missing"); got != before {
		t.Fatalf("after staged swap restart: attempts %d -> %d, want 0 re-reads", before, got)
	}
	if rows := st.rows(true, "missing"); len(rows) != 1 || rows[0].Body != "preservedlive" {
		t.Fatalf("live index lost after swap+restart: %+v", rows)
	}
}

func TestSearchRefusalSnapshotLegacyJSONWithoutMissingField(t *testing.T) {
	c, h, feed, st := indexRig(t, "refused", "missing")
	ctx := t.Context()
	// Seed a legacy assistant.search.refusals snapshot containing only Reset and Rows (no Missing key).
	legacy := map[string]any{
		"Reset": 0,
		"Rows": map[string]any{
			"server": map[string]any{
				"refused": map[string]any{
					"Key":     "private_segment",
					"Version": searchVersion(h.list[0]),
				},
			},
		},
	}
	if err := h.Store().PutSetting(ctx, refusalSetting, legacy); err != nil {
		t.Fatal(err)
	}
	feed.missing["missing"] = true
	c.searchSweep(ctx)
	if got := feed.attemptCount("refused"); got != 0 {
		t.Fatalf("legacy refusal was not restored: attempts=%d", got)
	}
	if got := feed.attemptCount("missing"); got != 1 {
		t.Fatalf("missing chat attempts = %d, want 1", got)
	}

	// Restart loads both the preserved legacy refusal and the newly persisted missing record.
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if feed.attemptCount("refused") != 0 || feed.attemptCount("missing") != 1 {
		t.Fatalf("after restart: refused=%d missing=%d, want 0 and 1", feed.attemptCount("refused"), feed.attemptCount("missing"))
	}
}

type countingSettingStore struct {
	*platformtest.MemStore
	puts int
}

func (s *countingSettingStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == refusalSetting {
		s.puts++
	}
	return s.MemStore.PutSetting(ctx, key, v)
}

func TestSearchMissingTranscriptBatchesSnapshotWriteAndPrunesGone(t *testing.T) {
	c, h, feed, _ := indexRig(t, "ghost-1", "ghost-2", "live")
	ctx := t.Context()
	cs := &countingSettingStore{MemStore: h.MemStore()}
	h.SetStore(cs)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	c.search.now = func() time.Time { return now }
	feed.missing["ghost-1"] = true
	feed.missing["ghost-2"] = true
	feed.items["live"] = longConversation(1, "hello")

	// Two missing transcripts in one sweep must batch into a single PutSetting call.
	c.searchSweep(ctx)
	if cs.puts != 1 {
		t.Fatalf("PutSetting calls after 2 missing chats = %d, want 1", cs.puts)
	}
	// A quiet sweep with no state changes must write nothing.
	c.searchSweep(ctx)
	if cs.puts != 1 {
		t.Fatalf("quiet sweep wrote snapshot: puts=%d, want 1", cs.puts)
	}
	var snap refusalSnapshot
	if ok, err := h.Store().Setting(ctx, refusalSetting, &snap); err != nil || !ok {
		t.Fatalf("read snapshot: ok=%v err=%v", ok, err)
	}
	if len(snap.Missing["server"]) != 2 {
		t.Fatalf("expected 2 persisted missing entries, got %+v", snap.Missing)
	}

	// Remove ghost-1 from inventory and advance past searchGoneAfter: cursorless missing entry is pruned.
	h.setList(h.list[1], h.list[2])
	c.searchSweep(ctx) // records gone[ghost-1] = now
	if cs.puts != 1 {
		t.Fatalf("recording gone timestamp wrote snapshot: puts=%d, want 1", cs.puts)
	}
	now = now.Add(searchGoneAfter + time.Second)
	c.searchSweep(ctx) // prunes ghost-1 and persists updated snapshot
	if cs.puts != 2 {
		t.Fatalf("pruning gone missing entry: puts=%d, want 2", cs.puts)
	}

	snap = refusalSnapshot{}
	if ok, err := h.Store().Setting(ctx, refusalSetting, &snap); err != nil || !ok {
		t.Fatalf("read snapshot after gone prune: ok=%v err=%v", ok, err)
	}
	if _, still := snap.Missing["server"]["ghost-1"]; still {
		t.Fatalf("gone cursorless missing entry was not pruned: %+v", snap.Missing)
	}
	if _, kept := snap.Missing["server"]["ghost-2"]; !kept {
		t.Fatalf("still-listed missing entry was dropped: %+v", snap.Missing)
	}
}

func TestSearchMissingZeroVersionAndEmptyCursorInvalidation(t *testing.T) {
	c, h, feed, st := indexRig(t, "zero-missing", "zero-live", "empty-cur")
	ctx := t.Context()
	h.mu.Lock()
	h.list[0].Rev = 0
	h.list[0].UpdatedAt = time.Unix(0, 0).UTC()
	h.list[1].Rev = 0
	h.list[1].UpdatedAt = time.Unix(0, 0).UTC()
	h.mu.Unlock()
	feed.missing["zero-missing"] = true
	feed.items["zero-live"] = longConversation(1, "alive")
	// empty-cur starts with a persisted empty DB cursor ("", 0).
	if err := st.PutSearchPage(ctx, "server", "empty-cur", "", 0, "", nil); err != nil {
		t.Fatal(err)
	}
	feed.missing["empty-cur"] = true

	c.searchSweep(ctx)
	if feed.attemptCount("zero-missing") != 1 || feed.attemptCount("zero-live") != 1 || feed.attemptCount("empty-cur") != 1 {
		t.Fatalf("initial attempts: zero-missing=%d zero-live=%d empty-cur=%d",
			feed.attemptCount("zero-missing"), feed.attemptCount("zero-live"), feed.attemptCount("empty-cur"))
	}

	// Restart: zero-missing (Version 0) is NOT re-read, empty-cur (HasCursor=true, "", 0) is NOT re-read.
	// Also add a brand-new unvisited version-0 chat and verify it IS read (not mistaken for missing).
	h.mu.Lock()
	h.list = append(h.list, proto.Session{SessionID: "zero-fresh", MachineID: "server", Assistant: true, Rev: 0, UpdatedAt: time.Unix(0, 0).UTC()})
	h.mu.Unlock()
	feed.items["zero-fresh"] = longConversation(1, "fresh")
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if feed.attemptCount("zero-missing") != 1 || feed.attemptCount("empty-cur") != 1 || feed.attemptCount("zero-fresh") != 1 {
		t.Fatalf("after restart: zero-missing=%d empty-cur=%d zero-fresh=%d, want 1/1/1",
			feed.attemptCount("zero-missing"), feed.attemptCount("empty-cur"), feed.attemptCount("zero-fresh"))
	}

	// Dropping the empty DB cursor ("", 0) must invalidate empty-cur's missing record via HasCursor mismatch.
	if err := st.DropSearchConversation(ctx, "server", "empty-cur"); err != nil {
		t.Fatal(err)
	}
	feed.missing["empty-cur"] = false
	feed.history["empty-cur"] = "h1"
	feed.items["empty-cur"] = longConversation(1, "reborn")
	restarted = newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(ctx)
	if cur, ok := st.cursor(true, "empty-cur"); !ok || cur.AfterSeq != 1 || feed.attemptCount("empty-cur") != 2 {
		t.Fatalf("dropping empty cursor did not invalidate missing: cur=%+v ok=%v attempts=%d", cur, ok, feed.attemptCount("empty-cur"))
	}
}

func TestSearchMissingDeletedBeforeLoadAndConcurrentDropSave(t *testing.T) {
	c, h, feed, st := indexRig(t, "ghost-del", "ghost-keep")
	ctx := t.Context()
	feed.missing["ghost-del"] = true
	feed.missing["ghost-keep"] = true
	c.searchSweep(ctx)

	// Simulate restart: before first sweep (!loaded), Drop is called for ghost-del and its deletion tombstone exists.
	// Drop must not overwrite the persisted snapshot with an empty one while !loaded, and restoreRefusals must filter
	// ghost-del out once loaded, keeping ghost-keep intact.
	restarted := newTestComponent(h)
	restarted.UseIndexFakes(feed.fetch, st)
	h.mu.Lock()
	h.deleted["ghost-del"] = true
	h.mu.Unlock()
	if err := restarted.Drop(ctx, "server", "ghost-del"); err != nil {
		t.Fatal(err)
	}
	var snap refusalSnapshot
	if ok, err := h.Store().Setting(ctx, refusalSetting, &snap); err != nil || !ok {
		t.Fatalf("snapshot after pre-load Drop: ok=%v err=%v", ok, err)
	}
	if _, ok := snap.Missing["server"]["ghost-keep"]; !ok {
		t.Fatalf("pre-load Drop wiped unrelated persisted missing record: %+v", snap.Missing)
	}
	restarted.searchSweep(ctx)
	snap = refusalSnapshot{}
	if ok, err := h.Store().Setting(ctx, refusalSetting, &snap); err != nil || !ok {
		t.Fatalf("snapshot after sweep: ok=%v err=%v", ok, err)
	}
	if _, still := snap.Missing["server"]["ghost-del"]; still {
		t.Fatalf("deleted missing entry survived restoreRefusals: %+v", snap.Missing)
	}
	if _, kept := snap.Missing["server"]["ghost-keep"]; !kept || feed.attemptCount("ghost-keep") != 1 {
		t.Fatalf("surviving missing entry lost or re-read: kept=%v attempts=%d", kept, feed.attemptCount("ghost-keep"))
	}

	// Concurrent Drop and searchSweep saveRefusals must be serialized and race-free.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 10 {
			restarted.searchSweep(ctx)
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			_ = restarted.Drop(ctx, "server", "ghost-del")
		}
	}()
	wg.Wait()
}

func TestSearchRestoreRefusalsTransientLedgerErrorPreservesSnapshot(t *testing.T) {
	c, h, feed, st := indexRig(t, "refused", "ghost")
	ctx := t.Context()
	cs := &countingSettingStore{MemStore: h.MemStore()}
	h.SetStore(cs)

	// Persist one permanent refusal (Rows) and one cursorless missing entry (Missing).
	c.UseIndexFakes(func(ctx context.Context, machine, session string, after int) (searchPage, error) {
		if session == "refused" {
			feed.mu.Lock()
			feed.attempts[session]++
			feed.mu.Unlock()
			return searchPage{}, &rpc.Error{Code: "private_segment"}
		}
		return feed.fetch(ctx, machine, session, after)
	}, st)
	feed.missing["ghost"] = true
	c.searchSweep(ctx)
	if feed.attemptCount("refused") != 1 || feed.attemptCount("ghost") != 1 {
		t.Fatalf("initial attempts: refused=%d ghost=%d, want 1/1", feed.attemptCount("refused"), feed.attemptCount("ghost"))
	}
	putsBeforeRestart := cs.puts
	if putsBeforeRestart == 0 {
		t.Fatal("expected initial snapshot to be persisted")
	}

	// Restart while ConversationDeleted returns a transient DB read error: restoreRefusals must abort without
	// dropping persisted Rows/Missing, without marking refusalsDirty, and without overwriting the snapshot.
	h.mu.Lock()
	h.deletedErr = errors.New("transient deletion ledger read error")
	h.mu.Unlock()

	restarted := newTestComponent(h)
	restarted.UseIndexFakes(c.search.fetch, st)
	if delay := restarted.searchSweep(ctx); delay != searchRetryAfter {
		t.Fatalf("sweep during transient ledger error returned delay %v, want %v", delay, searchRetryAfter)
	}
	if cs.puts != putsBeforeRestart {
		t.Fatalf("transient ledger error overwrote persisted snapshot: puts %d -> %d", putsBeforeRestart, cs.puts)
	}
	if feed.attemptCount("refused") != 1 || feed.attemptCount("ghost") != 1 {
		t.Fatalf("transient ledger error caused re-reads: refused=%d ghost=%d", feed.attemptCount("refused"), feed.attemptCount("ghost"))
	}
	var snap refusalSnapshot
	if ok, err := h.Store().Setting(ctx, refusalSetting, &snap); err != nil || !ok {
		t.Fatalf("read snapshot after transient error: ok=%v err=%v", ok, err)
	}
	if _, ok := snap.Rows["server"]["refused"]; !ok {
		t.Fatalf("persisted refusal row was lost: %+v", snap.Rows)
	}
	if _, ok := snap.Missing["server"]["ghost"]; !ok {
		t.Fatalf("persisted missing entry was lost: %+v", snap.Missing)
	}

	// Once the deletion ledger recovers, the next sweep restores both entries with zero re-reads and no rewrite.
	h.mu.Lock()
	h.deletedErr = nil
	h.mu.Unlock()
	restarted.searchSweep(ctx)
	if cs.puts != putsBeforeRestart {
		t.Fatalf("clean recovery sweep unexpectedly rewrote snapshot: puts %d -> %d", putsBeforeRestart, cs.puts)
	}
	if feed.attemptCount("refused") != 1 || feed.attemptCount("ghost") != 1 {
		t.Fatalf("recovery sweep re-read persisted entries: refused=%d ghost=%d, want 1/1",
			feed.attemptCount("refused"), feed.attemptCount("ghost"))
	}
	if ans := restarted.AnswerQuery(ctx, ""); ans.Indexed.Done != 1 || ans.Indexed.Total != 2 {
		t.Fatalf("progress after recovery = %+v, want done=1/2 (missing counts as done, refused does not)", ans.Indexed)
	}
}
