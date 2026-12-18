package kbhistory

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestHistoryAnchorsCacheEntryLimitEvictsAndReloadsOnMiss(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 12}},
		}},
	}
	// Seed 4 chats × 3 anchors = 12 anchors total.
	for chatIdx := range 4 {
		chatID := fmt.Sprintf("chat-%d", chatIdx)
		for pos := range 3 {
			p := strconv.Itoa(pos + 1)
			msg := history.SourceMessage{
				ID:       fmt.Sprintf("%s-%s", chatID, p),
				Position: p,
				At:       at.Add(time.Duration(chatIdx*10+pos) * time.Minute),
				Mine:     true,
				Text:     fmt.Sprintf("synthetic-message-%s-%s", chatID, p),
			}
			seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
				Chat:     chatID,
				Source:   "archive-a",
				Position: p,
				At:       msg.At,
				Mine:     true,
				Message:  &msg,
			})
		}
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Load with a tight entry budget (6 entries = at most 2 chats resident out of 4).
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 6, 1<<20)
	if err != nil {
		t.Fatalf("load with limits: %v", err)
	}
	if !c.evicted {
		t.Fatal("expected cache to enter evicted mode when anchor count exceeds maxEntries")
	}
	if len(c.Anchors) != 0 || c.anchorIndex != nil {
		t.Fatalf("evicted cache retained flat Anchors (%d) or anchorIndex", len(c.Anchors))
	}
	if got := c.residentAnchorCount(); got > 6 {
		t.Fatalf("resident entries = %d, want <= 6", got)
	}
	if c.lru == nil || c.lru.evictedEntries == 0 {
		t.Fatalf("expected LRU eviction metrics > 0, got %+v", c.lru)
	}

	// Reloading an evicted chat (chat-0) must miss, read from disk, and return all 3 exact anchors.
	beforeReloads := c.reloadCount
	got0, err := c.anchorsForChat("chat-0")
	if err != nil {
		t.Fatalf("anchorsForChat(chat-0): %v", err)
	}
	if c.reloadCount != beforeReloads+1 {
		t.Fatalf("expected disk reload on miss for chat-0: before=%d after=%d", beforeReloads, c.reloadCount)
	}
	if len(got0) != 3 || got0[0].Message == nil || got0[0].Message.Text != "synthetic-message-chat-0-1" {
		t.Fatalf("unexpected chat-0 anchors after miss reload: %+v", got0)
	}
	if got := c.residentAnchorCount(); got > 6 {
		t.Fatalf("resident entries after miss reload = %d, want <= 6", got)
	}

	// Second lookup of chat-0 must be a resident LRU hit with zero extra disk reload.
	got0Again, err := c.anchorsForChat("chat-0")
	if err != nil {
		t.Fatalf("second anchorsForChat(chat-0): %v", err)
	}
	if c.reloadCount != beforeReloads+1 || len(got0Again) != 3 {
		t.Fatalf("expected cache hit for hot chat-0: reloads=%d len=%d", c.reloadCount, len(got0Again))
	}

	// All 4 distinct chats remain visible in chatOrder/chatSources even when evicted.
	if len(c.chatOrder) != 4 {
		t.Fatalf("tracked chat count = %d, want 4", len(c.chatOrder))
	}
}

func TestHistoryAnchorsCacheByteLimitEvictsLargePayloads(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 6}},
		}},
	}
	// 6 chats with ~2 KiB message payloads each (entry count is tiny, byte budget is tight).
	for i := range 6 {
		chatID := fmt.Sprintf("heavy-%d", i)
		msg := history.SourceMessage{
			ID:       fmt.Sprintf("m-%d", i),
			Position: "10",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
			Text:     strings.Repeat("a", 2048),
		}
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     chatID,
			Position: "10",
			At:       msg.At,
			Mine:     true,
			Message:  &msg,
		})
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	const byteBudget int64 = 5500 // fits ~2 heavy chats, well below entry cap 100
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 100, byteBudget)
	if err != nil {
		t.Fatalf("load with byte budget: %v", err)
	}
	if !c.evicted {
		t.Fatal("expected byte-budget eviction even when entry count < maxEntries")
	}
	if got := c.residentAnchorBytes(); got > byteBudget {
		t.Fatalf("resident bytes = %d, want <= %d", got, byteBudget)
	}

	// Verify an evicted heavy chat reloads its full payload accurately.
	got, err := c.anchorsForChat("heavy-0")
	if err != nil {
		t.Fatalf("anchorsForChat(heavy-0): %v", err)
	}
	if len(got) != 1 || got[0].Message == nil || len(got[0].Message.Text) != 2048 {
		t.Fatalf("reloaded heavy-0 payload mismatch: %+v", got)
	}
	if b := c.residentAnchorBytes(); b > byteBudget {
		t.Fatalf("resident bytes after reload = %d, want <= %d", b, byteBudget)
	}
}

func TestHistoryAnchorsCacheEvictedCompactionAndPendingMergeAreLossless(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}},
		}},
	}
	for i := range 5 {
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     fmt.Sprintf("c-%d", i),
			Position: "1",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
		})
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Load with entry cap 2 so c-0..c-2 are evicted on load.
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted || c.residentAnchorCount() > 2 {
		t.Fatalf("expected evicted cache bounded to <=2, evicted=%v count=%d", c.evicted, c.residentAnchorCount())
	}

	// Add an upgrade to evicted chat c-0 (adding Mention: true) and a brand-new position "2".
	c.addAnchor(history.HistoryAnchor{Chat: "c-0", Position: "1", At: at, Mention: true})
	c.addAnchor(history.HistoryAnchor{Chat: "c-0", Position: "2", At: at.Add(time.Hour), Mine: true})

	// Before saving, anchorsForChat(c-0) must already see disk + uncommitted pending merges.
	preSave, err := c.anchorsForChat("c-0")
	if err != nil {
		t.Fatalf("pre-save anchorsForChat(c-0): %v", err)
	}
	if len(preSave) != 2 || !preSave[0].Mine || !preSave[0].Mention || preSave[1].Position != "2" {
		t.Fatalf("pre-save merge for evicted chat failed: %+v", preSave)
	}

	// Force compaction while evicted; evicted chats c-1..c-4 must all survive on disk.
	c.needsCompact = true
	saveAnchorJournalTestCache(t, data, c, 1)
	if c.residentAnchorCount() > 2 {
		t.Fatalf("resident count after compaction = %d, want <= 2", c.residentAnchorCount())
	}

	// Recount year hits while evicted must match exact deduplicated total (6 unique anchors).
	c.recountYearHits(&c.Years[0], true)
	if c.Years[0].Hits != 6 {
		t.Fatalf("recountYearHits while evicted = %d, want 6", c.Years[0].Hits)
	}

	// Reload with unbounded defaults and confirm zero anchors were lost during evicted compaction.
	full, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Anchors) != 6 {
		t.Fatalf("reloaded total anchors after evicted compaction = %d, want 6", len(full.Anchors))
	}
	var c0Pos1 *history.HistoryAnchor
	for i := range full.Anchors {
		if full.Anchors[i].Chat == "c-0" && full.Anchors[i].Position == "1" {
			c0Pos1 = &full.Anchors[i]
		}
	}
	if c0Pos1 == nil || !c0Pos1.Mine || !c0Pos1.Mention {
		t.Fatalf("upgraded evicted anchor lost across compaction: %+v", c0Pos1)
	}
}

func TestHistoryAnchorsOversizedSingleChatDoesNotPinPastBudget(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 10}},
		}},
	}
	for i := range 10 {
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     "mega-chat",
			Position: strconv.Itoa(i + 1),
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
		})
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Budget of 4 entries is smaller than mega-chat alone (10 entries).
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 4, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted || c.residentAnchorCount() > 4 {
		t.Fatalf("oversized chat pinned cache: evicted=%v resident=%d", c.evicted, c.residentAnchorCount())
	}
	got, err := c.anchorsForChat("mega-chat")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("oversized chat miss reload returned %d anchors, want 10", len(got))
	}
	if c.residentAnchorCount() > 4 {
		t.Fatalf("oversized chat stayed pinned after miss reload: resident=%d", c.residentAnchorCount())
	}
}

func TestHistoryAnchorsSummaryMatchesCompletionAndUnlistedSemantics(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	c := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   false,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}},
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "listed-1", Source: testSource, Position: "1", At: at, Mine: true},
			{Chat: "unlisted-1", Source: "other-archive", Position: "2", At: at, Mine: true},
		},
	}
	saveAnchorJournalTestCache(t, data, c, 0)
	// Append a delta marking Done=true and adding a second unlisted chat.
	c.Done = true
	c.Years[0].Done = true
	c.Years[0].Periods[0].Done = true
	c.addAnchor(history.HistoryAnchor{Chat: "unlisted-2", Source: testSource, Position: "3", At: at, Mention: true})
	saveAnchorJournalTestCache(t, data, c, 1)

	summary, err := loadHistoryAnchorsSummary(data, testSource)
	if err != nil {
		t.Fatalf("loadHistoryAnchorsSummary: %v", err)
	}
	if !summary.Done || !summary.covers(since) {
		t.Fatalf("summary completion mismatch: done=%v covers=%v", summary.Done, summary.covers(since))
	}
	if len(summary.chatOrder) != 3 || summary.chatSources["unlisted-1"] != "other-archive" {
		t.Fatalf("summary chats = %v sources=%v", summary.chatOrder, summary.chatSources)
	}

	// Verify syncPositions + unreadableHits work end-to-end against an evicted cache.
	ht, w, st := proofFixture(t)
	m := ht.src.convs["g"][100]
	m.Mine = true
	evictYear := m.At.UTC().Year()
	evictSince := time.Date(evictYear, 1, 1, 0, 0, 0, 0, time.UTC)
	evictUntil := time.Date(evictYear, 12, 31, 23, 59, 59, 0, time.UTC)
	evictSeed := &historyAnchorsCache{
		Source: testSource,
		Since:  evictSince,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: evictYear, Since: evictSince, Until: evictUntil, Done: true,
			Periods: []historyAnchorPeriod{{Since: evictSince, Until: evictUntil, Done: true, Hits: 3}},
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: m.Position, At: m.At, Mine: true, Message: &m},
			{Chat: "other-1", Position: "1", At: m.At, Mine: true},
			{Chat: "other-2", Position: "2", At: m.At, Mine: true},
		},
	}
	saveAnchorJournalTestCache(t, ht.data, evictSeed, 0)
	bounded, err := loadHistoryAnchorsWithLimits(ht.data, testSource, 1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !bounded.evicted {
		t.Fatal("expected evicted cache in syncPositions/unreadableHits check")
	}
	st.Positions = nil
	changed, nonNumeric, err := bounded.syncPositions(ht.e, w, st, nil)
	if err != nil || !changed || nonNumeric || st.Positions == nil || len(st.Positions.Anchors) != 1 || st.Positions.Anchors[0].Pos != 100 {
		t.Fatalf("syncPositions on evicted cache: changed=%v nonNumeric=%v err=%v ps=%+v", changed, nonNumeric, err, st.Positions)
	}
	w.cache = bounded
	page := history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}
	if err := ht.d.unreadableHits(context.Background(), ht.e, w, st, page); err != nil {
		t.Fatalf("unreadableHits on evicted cache: %v", err)
	}
	if got := ht.kept("g"); len(got) != 1 {
		t.Fatalf("unreadableHits kept %v on evicted cache, want 1 message", got)
	}
}
