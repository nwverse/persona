package kbtools_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/kbtools/kbtoolstest"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

func TestMemoryScenePreservesPoolMetadata(t *testing.T) {
	pool := memoryapp.CachedPool([]memoryapp.Entry{{}}, false, []string{"pool"}, 4096, map[string]int{"old": 2}, nil)
	r := &kbtoolstest.SceneReader{Scene: []extmgr.MemorySourceRead{{Err: context.DeadlineExceeded}}}
	read := func() memoryapp.Merged { return kbtools.ReadScene(t.Context(), r, memoryapp.Scene{}, true, pool) }
	if b := read(); b.Tagged() || b.Budget() != 4096 || !slices.Equal(b.Names(), pool.Names()) || b.Drops()["old"] != 2 || len(b.Entries()) != len(pool.Entries()) {
		t.Fatal(b)
	}
	if r.Budget <= 0 || r.Budget > 350*time.Millisecond {
		t.Fatalf("legacy budget: %s", r.Budget)
	}
	r.Scene = append(r.Scene, extmgr.MemorySourceRead{Name: "new", Extension: "sample", Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "added", Text: "sample", Status: "active"}}}}, Drops: map[string]int{"where": 1}})
	if b := read(); b.Tagged() || b.Budget() != 4096 || !slices.Equal(b.Names(), []string{"new", "pool"}) || b.Drops()["old"] != 2 || b.Drops()["sample/where"] != 1 || len(pool.Drops()) != 1 {
		t.Fatal(b)
	}
}
