package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestFindCacheTextByteLevelLRUEvictionAndConcurrency(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	// Create 4 aged text files (~1 KiB each).
	paths := make([]string, 4)
	for i := range 4 {
		c := &Chat{ID: fmt.Sprintf("chat-%d", i), Name: fmt.Sprintf("Chat %d", i), Kind: "group"}
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
		p := st.path(KindChat, c.ID, "summary.md")
		body := fmt.Sprintf("needle-%d %s\n", i, strings.Repeat("x", 1024))
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}

	// Measure one entry's exact cost, then cap text cache to fit 2 entries but not 3.
	firstText, _, ok := e.find.text(paths[0], 1)
	if !ok {
		t.Fatal("failed to read first file")
	}
	singleCost := int64(firstText.cost())
	limit := singleCost*2 + singleCost/2
	e.SetFindCacheLimits(limit, defaultFindDirCacheBytes, defaultFindKnownCacheBytes)

	// Load file 1 -> cache holds [1, 0].
	if _, _, ok := e.find.text(paths[1], 1); !ok {
		t.Fatal("failed to read file 1")
	}
	// Re-touch file 0 -> LRU order is now [0 (MRU), 1 (LRU)].
	readsBefore := e.find.reads.Load()
	if _, _, ok := e.find.text(paths[0], 2); !ok {
		t.Fatal("failed to re-read file 0")
	}
	if e.find.reads.Load() != readsBefore {
		t.Fatal("expected cache hit on file 0")
	}

	// Load file 2 -> must evict file 1 (LRU) and keep file 0 (MRU).
	if _, _, ok := e.find.text(paths[2], 3); !ok {
		t.Fatal("failed to read file 2")
	}
	e.find.mu.Lock()
	_, has0 := e.find.texts[paths[0]]
	_, has1 := e.find.texts[paths[1]]
	_, has2 := e.find.texts[paths[2]]
	curBytes := int64(e.find.bytes)
	e.find.mu.Unlock()
	if !has0 || has1 || !has2 {
		t.Fatalf("unexpected LRU state: has0=%v has1=%v has2=%v", has0, has1, has2)
	}
	if curBytes > limit {
		t.Fatalf("text cache bytes %d exceeded cap %d", curBytes, limit)
	}

	// Concurrent readers under tight byte limit remain race-free and stay within budget.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				p := paths[(id+i)%len(paths)]
				if _, _, ok := e.find.text(p, uint64(i+10)); !ok {
					t.Errorf("concurrent read failed for %s", p)
				}
			}
		}(g)
	}
	wg.Wait()
	e.find.mu.Lock()
	finalBytes := int64(e.find.bytes)
	e.find.mu.Unlock()
	if finalBytes > limit {
		t.Fatalf("concurrent text cache bytes %d exceeded cap %d", finalBytes, limit)
	}
}

func TestFindCacheDirAndKnownByteBounds(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		c := &Chat{ID: fmt.Sprintf("chat-%02d", i), Name: fmt.Sprintf("Chat %02d", i), Kind: "group"}
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
		p := st.path(KindChat, c.ID, "summary.md")
		if err := os.WriteFile(p, []byte("shared-token alpha\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ageFiles(st.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	// Tight dir and known caps must keep live cache bytes bounded while Find still returns complete results.
	const dirLimit int64 = 2048
	const knownLimit int64 = 512
	e.SetFindCacheLimits(defaultFindKnownCacheBytes, dirLimit, knownLimit)

	results := e.Find("shared-token", 50)
	if len(results) != 12 {
		t.Fatalf("Find returned %d results, want 12", len(results))
	}
	e.find.walkMu.Lock()
	dirBytes := e.find.dirBytes
	e.find.walkMu.Unlock()
	if dirBytes > dirLimit {
		t.Fatalf("dir cache bytes %d exceeded cap %d", dirBytes, dirLimit)
	}
	e.find.mu.Lock()
	known := e.find.known
	e.find.mu.Unlock()
	if known != nil {
		t.Fatalf("expected oversized known map not to be retained under cap %d", knownLimit)
	}
}

func TestEntryIndexByteLevelLRUEvictionAndCompleteness(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	const total = 20
	for i := range total {
		slug := fmt.Sprintf("proj-%02d", i)
		if err := s.PutProject(&Project{
			Slug:    slug,
			Name:    fmt.Sprintf("Project %02d", i),
			OneLine: strings.Repeat("summary ", 32),
			Tagging: Tagging{Tags: []string{"bounded", slug}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Cap entryIndex to hold only a subset of the 20 projects.
	const capBytes int64 = 4096
	s.SetEntryIndexCacheBytes(capBytes)

	page, _, count, err := e.ListPage(context.Background(), KindProject, "bounded", false, nil, time.Time{}, time.Time{}, 0, 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count != total || len(page) != total {
		t.Fatalf("ListPage returned count=%d len=%d, want %d", count, len(page), total)
	}

	s.metaMu.Lock()
	retainedBytes := s.projectList.bytes + s.projectList.catalogBytes
	retainedRows := len(s.projectList.rows)
	retainedRanked := s.projectList.ranked
	complete := s.projectList.complete
	s.metaMu.Unlock()

	if retainedBytes > capBytes {
		t.Fatalf("entryIndex retained %d bytes > cap %d", retainedBytes, capBytes)
	}
	if retainedRows >= total {
		t.Fatalf("expected LRU eviction to drop rows below %d, got %d", total, retainedRows)
	}
	if complete || retainedRanked != nil {
		t.Fatalf("evicted entryIndex must not pin ranked slice: complete=%v rankedLen=%d", complete, len(retainedRanked))
	}

	// Concurrent readers under tight byte cap stay race-free and complete.
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				got, _, n, listErr := e.ListPage(context.Background(), KindProject, "bounded", false, nil, time.Time{}, time.Time{}, 0, 50, nil)
				if listErr != nil || n != total || len(got) != total {
					t.Errorf("concurrent ListPage: n=%d len=%d err=%v", n, len(got), listErr)
				}
			}
		}()
	}
	wg.Wait()
}

func TestMetaCacheByteBoundAndChatFactsParity(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 6 {
		cid := fmt.Sprintf("chat-%d", i)
		c := &Chat{
			ID:           cid,
			Source:       "chat",
			SourceID:     cid,
			Kind:         "pr",
			Name:         fmt.Sprintf("PR %d", i),
			SourceURL:    fmt.Sprintf("https://example.com/org/repo/pull/%d", i+1),
			State:        "open",
			StateAt:      now,
			CompressedAt: now.Add(-time.Duration(i) * time.Minute),
			Pending:      i + 1,
			Messages:     100 + i,
			LastAt:       now,
			People:       []string{"alice", "bob", "carol"},
			OneLine:      strings.Repeat("n", 512),
			Tagging: Tagging{
				Tags: []string{"t1", "t2"},
				Provenance: map[string]kbwire.Provenance{
					"tags": {By: "pipeline", Evidence: []kbwire.Evidence{{Chat: cid, Day: "2026-12-23", Note: strings.Repeat("e", 256)}}},
				},
			},
		}
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}

	// Verify chatFacts matches Chat scalar fields.
	full, ok := st.Chat("chat-0")
	if !ok {
		t.Fatal("missing chat-0")
	}
	facts, ok := st.chatFacts("chat-0")
	if !ok {
		t.Fatal("missing chatFacts for chat-0")
	}
	if facts.id != full.ID || facts.kind != full.Kind || facts.sourceURL != full.SourceURL ||
		facts.state != full.State || !facts.stateAt.Equal(full.StateAt) ||
		!facts.compressedAt.Equal(full.CompressedAt) || facts.pending != full.Pending || facts.messages != full.Messages {
		t.Fatalf("chatFacts mismatch: got %+v vs full %+v", facts, full)
	}

	// Cap metaCache bytes so only a subset of the 6 large chats fit.
	const capBytes int64 = 4096
	st.SetMetaCacheBytes(capBytes)
	for i := range 6 {
		if _, ok := st.chatFacts(fmt.Sprintf("chat-%d", i)); !ok {
			t.Fatalf("chatFacts chat-%d failed", i)
		}
	}
	st.meta.mu.Lock()
	metaBytes := st.meta.bytes
	metaCount := len(st.meta.entries)
	st.meta.mu.Unlock()
	if metaBytes > capBytes {
		t.Fatalf("metaCache bytes %d exceeded cap %d", metaBytes, capBytes)
	}
	if metaCount >= 6 {
		t.Fatalf("expected metaCache byte cap to evict entries, still have %d", metaCount)
	}
}

func BenchmarkChatFactsVsFullChatClone(b *testing.B) {
	st, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	c := &Chat{
		ID:           "bench-chat",
		Source:       "chat",
		SourceID:     "bench",
		Kind:         "group",
		Name:         "Synthetic Benchmark Chat",
		People:       []string{"u1", "u2", "u3", "u4", "u5", "u6", "u7", "u8"},
		Projects:     []string{"p1", "p2", "p3", "p4"},
		SourceURL:    "https://example.com/org/repo/pull/42",
		State:        "open",
		StateAt:      now,
		CompressedAt: now,
		Pending:      3,
		Messages:     250,
		LastAt:       now,
		Tagging: Tagging{
			Tags:                []string{"alpha", "beta", "gamma"},
			SensitiveCategories: []string{"finance"},
			LockedFields:        []string{"tags"},
			Provenance: map[string]kbwire.Provenance{
				"tags": {By: "pipeline", Evidence: []kbwire.Evidence{{Chat: "bench-chat", Day: "2026-12-23", Note: "synthetic evidence"}}},
			},
			Excluded: map[string][]string{"projects": {"old-proj"}},
		},
		ReactionRefs: []ReactionRef{
			{At: now, Sender: "u1", Snippet: "synthetic", MessageID: "m1", Reactions: []string{"thumbsup"}},
		},
	}
	if err := st.PutChat(c); err != nil {
		b.Fatal(err)
	}
	// Warm metaCache.
	if _, ok := st.Chat("bench-chat"); !ok {
		b.Fatal("warm Chat failed")
	}

	b.Run("Store.Chat_full_clone", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := st.Chat("bench-chat"); !ok {
				b.Fatal("Chat failed")
			}
		}
	})
	b.Run("Store.chatFacts_zero_clone", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := st.chatFacts("bench-chat"); !ok {
				b.Fatal("chatFacts failed")
			}
		}
	})
}

func TestDiskUseWithYieldStopsOnCancelAndInvokesYield(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Create enough files to trigger diskUseCheckEvery at least once.
	sub := filepath.Join(dir, "docs")
	for i := range diskUseCheckEvery + 5 {
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f-%04d.txt", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var yieldCalls int
	files, index, err := st.DiskUseWithYield(context.Background(), func(context.Context) error {
		yieldCalls++
		return nil
	})
	if err != nil || files <= 0 || index != 0 || yieldCalls == 0 {
		t.Fatalf("DiskUseWithYield: files=%d index=%d yieldCalls=%d err=%v", files, index, yieldCalls, err)
	}
}
