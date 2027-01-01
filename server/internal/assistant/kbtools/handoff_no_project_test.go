package kbtools

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/kb"
)

// When a task names no project and cross-project recall is enabled, the opening read uses the same
// all-shared-project scope as WorkerSearch instead of an empty project filter.
func TestPrepareHandoffWithoutProjectUsesCrossProjectScope(t *testing.T) {
	h := &crossProjectHost{newHost(t), true}
	if err := h.e.Store.PutProject(&kb.Project{Slug: "beta", Name: "Beta", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	var got wire.MemoryEntriesParams
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		got = p
		return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: true, Entries: []wire.MemoryEntry{projectHit("beta")}}}
	})
	c := NewWithSync(h, reader, WithWorkerCrossProjectSearch(h.WorkerCrossProjectSearch))
	trace := BeginWorkerHandoff()
	rows, check := c.prepareHandoff(context.Background(), "browser gate", "", "en", func(context.Context) bool { return true }, trace)
	if len(rows) != 1 || check == nil {
		t.Fatalf("opening rows=%d outcome=%s", len(rows), trace.outcome)
	}
	if !got.AllSharedProjects || len(got.Projects) != 0 {
		t.Fatalf("scope=%+v, want AllSharedProjects with no Projects", got)
	}
}

// With the switch off, an empty project keeps the old behavior: the read is not widened.
func TestPrepareHandoffWithoutProjectStaysScopedWhenSwitchOff(t *testing.T) {
	h := &crossProjectHost{newHost(t), false}
	var got wire.MemoryEntriesParams
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		got = p
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{}}}
	})
	c := NewWithSync(h, reader, WithWorkerCrossProjectSearch(h.WorkerCrossProjectSearch))
	trace := BeginWorkerHandoff()
	rows, _ := c.prepareHandoff(context.Background(), "browser gate", "", "en", func(context.Context) bool { return true }, trace)
	if len(rows) != 0 {
		t.Fatalf("rows=%d", len(rows))
	}
	if got.AllSharedProjects {
		t.Fatalf("scope=%+v widened despite switch off", got)
	}
}
