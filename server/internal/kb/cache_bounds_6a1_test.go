package kb

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// EntryCountsWithYield reaches its cooperative checkpoint after 256 chats and propagates the yield's cancellation.
func TestEntryCountsWithYieldChecksDuringChatScan(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.MkdirAll(st.path(KindChat, fmt.Sprintf("chat-%03d", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{Store: st}
	stop := errors.New("synthetic yield stop")
	calls := 0
	_, err = e.EntryCountsWithYield(context.Background(), func(context.Context) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("EntryCountsWithYield error = %v, want the yield error", err)
	}
	if calls != 1 {
		t.Fatalf("yield calls = %d, want 1 at the 256-chat checkpoint", calls)
	}
}

// Ten thousand synthetic directory listings must stay under the configured byte ceiling instead of accumulating
// forever. A single listing larger than the cap is used by the current walk but not retained.
func TestFindDirsCacheByteCapAndIdleWalkRelease(t *testing.T) {
	c := &findCache{}
	const limit = int64(256 << 10)
	c.maxDirBytes.Store(limit)

	for i := range 10000 {
		dir := fmt.Sprintf("/synthetic/chats/chat-%d", i)
		l := &dirListing{
			stat: fileStat{path: dir},
			ents: []dirEnt{{rel: fmt.Sprintf("chats/chat-%d/meta.json", i)}},
		}
		l.bytes = dirListingBytes(dir, l)
		c.keepDir(dir, l)
	}
	if c.dirBytes > limit {
		t.Fatalf("cached dirs use %d bytes, cap %d", c.dirBytes, limit)
	}
	if len(c.dirs) == 0 {
		t.Fatal("bounded directory cache retained nothing")
	}

	bigDir := "/synthetic/big-directory"
	big := &dirListing{stat: fileStat{path: bigDir}, ents: make([]dirEnt, 5000)}
	for i := range big.ents {
		big.ents[i].rel = fmt.Sprintf("big/file-%d.md", i)
	}
	big.bytes = dirListingBytes(bigDir, big)
	c.keepDir(bigDir, big)
	if _, ok := c.dirs[bigDir]; ok {
		t.Fatal("a listing larger than the cap was retained")
	}

	c.walk = &dirWalk{files: []*dirEnt{{rel: "cached"}}}
	c.scratch[0] = []*dirEnt{{rel: "scratch"}}
	c.walkAt = time.Now().Add(-time.Hour)
	dirsBefore := len(c.dirs)
	c.trimWalkIdle(time.Now())
	if c.walk != nil || len(c.scratch[0]) != 0 || len(c.scratch[1]) != 0 {
		t.Fatalf("idle walk not released: walk=%v scratch=%v", c.walk, c.scratch)
	}
	if len(c.dirs) != dirsBefore {
		t.Fatalf("idle trim dropped bounded dirs: %d -> %d", dirsBefore, len(c.dirs))
	}
}

func addSyntheticEntryRows(idx *entryIndex, prefix string, count int, size int64) {
	if idx.rows == nil {
		idx.rows = map[string]*indexedEntry{}
		idx.order = list.New()
	}
	for i := range count {
		id := fmt.Sprintf("%s-%d", prefix, i)
		row := &indexedEntry{entry: Entry{ID: id}, size: size}
		row.elem = idx.order.PushFront(id)
		idx.rows[id] = row
		idx.bytes += size
	}
	idx.complete = true
	idx.ranked = []*Entry{{ID: prefix}}
}

// KB_ENTRY_INDEX_CACHE_BYTES is one total for project and people rows, not an independent allowance for each.
func TestEntryIndexesShareOneByteBudget(t *testing.T) {
	s := &Store{}
	s.entryBudget.maxBytes.Store(4096)
	s.projectList.budget = &s.entryBudget
	s.peopleList.budget = &s.entryBudget
	addSyntheticEntryRows(&s.projectList, "project", 20, 300)
	addSyntheticEntryRows(&s.peopleList, "person", 20, 300)

	s.SetEntryIndexCacheBytes(4096)
	total := s.projectList.bytes + s.peopleList.bytes + s.projectList.catalogBytes + s.peopleList.catalogBytes
	if total > 4096 {
		t.Fatalf("shared entry indexes use %d bytes, want <= 4096", total)
	}
	if s.projectList.byteLimit() != 4096 || s.peopleList.byteLimit() != 4096 {
		t.Fatalf("limits = %d/%d, want the shared 4096", s.projectList.byteLimit(), s.peopleList.byteLimit())
	}
	if s.projectList.complete || s.projectList.ranked != nil {
		t.Fatal("evicted project index kept a complete ranking")
	}

	ro, err := OpenReadOnly(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if ro.projectList.budget != &ro.entryBudget || ro.peopleList.budget != &ro.entryBudget {
		t.Fatal("read-only store did not use the shared entry-index budget")
	}
}

// Maintenance clears its per-pass bitsets and membership maps before returning, even when no merge is needed.
func TestSearchMaintainReleasesBuildState(t *testing.T) {
	u := &indexUpdate{
		snap:     &searchSnap{},
		seen:     make([]bitset, 3),
		alive:    make([]bitset, 3),
		logSeen:  map[string]bool{"a": true},
		logAlive: map[string]bool{"a": true},
		logLen:   0,
	}
	if err := u.maintain(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if u.seen != nil || u.alive != nil || u.logSeen != nil || u.logAlive != nil {
		t.Fatalf("maintenance retained build state: seen=%v alive=%v logSeen=%v logAlive=%v",
			u.seen, u.alive, u.logSeen, u.logAlive)
	}
}

// Chat facts and distill reads are also bounded by estimated retained bytes and refuse new entries once full.
func TestChatFactsAndDistillByteCaps(t *testing.T) {
	facts := &chatFactsIndex{}
	facts.maxBytes.Store(2048)
	for i := range 100 {
		p := fmt.Sprintf("chats/chat-%d/meta.json", i)
		facts.put(p, metaStamp{size: int64(i)}, chatFacts{id: fmt.Sprintf("chat-%d", i), kind: KindChat})
	}
	if facts.bytes > 2048 {
		t.Fatalf("chat facts use %d bytes, want <= 2048", facts.bytes)
	}
	if facts.size() == 0 || facts.size() == 100 {
		t.Fatalf("chat facts retained %d entries, want a bounded subset", facts.size())
	}

	distill := &distillFileCache[string]{maxBytes: 2048}
	dir := t.TempDir()
	for i := range 100 {
		path := filepath.Join(dir, fmt.Sprintf("summary-%d.md", i))
		if err := os.WriteFile(path, []byte("synthetic summary text"), 0o600); err != nil {
			t.Fatal(err)
		}
		distill.read(distillSourceKey{kind: KindChat, id: fmt.Sprintf("chat-%d", i)}, path,
			func(raw []byte, _ error) string { return string(raw) })
	}
	if distill.bytes > 2048 {
		t.Fatalf("distill cache uses %d bytes, want <= 2048", distill.bytes)
	}
	if len(distill.entries) == 0 || len(distill.entries) == 100 {
		t.Fatalf("distill cache retained %d entries, want a bounded subset", len(distill.entries))
	}
}

// The three alias snapshots share one small budget; an oversized result is returned to its caller but not retained.
func TestItemAliasSnapshotByteCap(t *testing.T) {
	a := &itemAliasIndex{maxBytes: 1024}
	big := make(map[string]string, 1000)
	for i := range 1000 {
		big[fmt.Sprintf("synthetic alias %d", i)] = fmt.Sprintf("doc-%d", i)
	}
	a.publish(0, 0, big)
	if snap := a.snapshot[0].Load(); snap != nil {
		t.Fatalf("oversized alias snapshot retained with %d bytes", snap.bytes)
	}
	a.publish(0, 0, map[string]string{"one": "doc-1"})
	if snap := a.snapshot[0].Load(); snap == nil || len(snap.names) != 1 {
		t.Fatal("small alias snapshot was not retained")
	}
}

// An idle search snapshot is dropped from memory while its files remain; the next search reloads transparently.
func TestSearchSnapshotIdleUnloadAndReload(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "segment.synthetic")
	if err := os.WriteFile(sentinel, []byte("synthetic segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	ix := &searchIndex{}
	ix.state.Store(&indexState{snap: &searchSnap{}})
	ix.lastUsed.Store(time.Now().Add(-time.Hour).UnixNano())
	ix.unloadIdle(time.Now())
	if ix.state.Load() != nil {
		t.Fatal("idle search snapshot still published")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("idle unload touched a segment file: %v", err)
	}
	if snap := ix.snapshot(dir, false); snap == nil {
		t.Fatal("next search did not reload an index snapshot")
	}
	if ix.state.Load() == nil {
		t.Fatal("reloaded snapshot was not published")
	}
}
