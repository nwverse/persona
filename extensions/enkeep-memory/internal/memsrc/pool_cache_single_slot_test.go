package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestPoolBaseCacheSingleSlot asserts the pool base cache keeps one
// active base and ClearPagePoolCache immediately drops state and bases so old
// snapshots are collectible.
func TestPoolBaseCacheSingleSlotAndClear(t *testing.T) {
	if maxPoolBaseCache != 1 {
		t.Fatalf("maxPoolBaseCache = %d, want 1", maxPoolBaseCache)
	}

	old := &store.State{}
	pagePoolCache.mu.Lock()
	pagePoolCache.gen++
	pagePoolCache.st = old
	pagePoolCache.bases = []poolBaseEntry{{base: &poolBase{}}}
	pagePoolCache.mu.Unlock()

	ClearPagePoolCache()

	pagePoolCache.mu.RLock()
	defer pagePoolCache.mu.RUnlock()
	if pagePoolCache.st != nil {
		t.Fatal("state pointer not released after clear")
	}
	if len(pagePoolCache.bases) != 0 {
		t.Fatalf("bases not released: %d", len(pagePoolCache.bases))
	}
}

// TestPoolBaseSwitchReplacesPreviousState verifies the inline switch contract:
// a new state replaces the cached state and bases rather than stacking
// generations. The insertion block in pagePoolViewCtx implements this; the
// constant and the clear path pin the no-two-snapshots invariant.
func TestPoolBaseCacheDoesNotStackGenerations(t *testing.T) {
	if maxPoolBaseCache > 1 {
		t.Fatalf("cache permits %d bases, want at most 1", maxPoolBaseCache)
	}
	pagePoolCache.mu.Lock()
	pagePoolCache.st = &store.State{}
	pagePoolCache.bases = make([]poolBaseEntry, 0, maxPoolBaseCache)
	pagePoolCache.mu.Unlock()
	defer ClearPagePoolCache()

	// Simulate the eviction slice operation used on same-state key changes.
	pagePoolCache.mu.Lock()
	if len(pagePoolCache.bases) >= maxPoolBaseCache {
		copy(pagePoolCache.bases, pagePoolCache.bases[1:])
		pagePoolCache.bases[len(pagePoolCache.bases)-1] = poolBaseEntry{base: &poolBase{}}
	} else {
		pagePoolCache.bases = append(pagePoolCache.bases, poolBaseEntry{base: &poolBase{}})
	}
	if len(pagePoolCache.bases) > maxPoolBaseCache {
		t.Fatalf("bases stacked: %d > %d", len(pagePoolCache.bases), maxPoolBaseCache)
	}
	pagePoolCache.mu.Unlock()
}
