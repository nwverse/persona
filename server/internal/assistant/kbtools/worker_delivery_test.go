package kbtools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestReviewDelivery(t *testing.T) {
	for _, mode := range []string{"local", "sensitive", "merged", "retired", "switch", "pageSensitive", "pageMerged", "pageGeneration", "noProject", "timeout", "disabled", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			h := newHost(t)
			h.e.Store.RecordSourceEvents = func() bool { return true }
			for _, slug := range []string{"atlas", "beta", "gamma"} {
				if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Browser gate"}}); err != nil {
					t.Fatal(err)
				}
			}
			hit := projectHit("beta")
			if mode == "retired" {
				if err := h.e.AppendProjectMemory("beta", kb.ProjectMemoryRecord{ID: "old", Type: kb.ProjectMemoryDecision, Decision: hit.Text, Verification: kb.ProjectMemoryAccepted}); err != nil {
					t.Fatal(err)
				}
			}
			modify := func() {
				p := &kb.Project{Slug: "beta", Status: "active"}
				switch mode {
				case "local":
					p.LocalOnly = true
				case "sensitive", "pageSensitive":
					p.SensitiveCategories = []string{"health"}
				case "merged", "pageMerged":
					p.Status = "merged"
				case "retired":
					if _, err := h.e.RetireProjectMemory("beta", "old", "obsolete", kb.ProjectMemoryOwner, time.Now()); err != nil {
						t.Fatal(err)
					}
					return
				default:
					return
				}
				if err := h.e.Store.PutProject(p); err != nil {
					t.Fatal(err)
				}
			}
			reader := &versionedWorker{generation: 1}
			calls, flags := 0, 0
			task := "task"
			enabled := func(ctx context.Context) bool {
				flags++
				if flags == 3 {
					if mode == "switch" {
						return false
					}
					modify()
				}
				return mode != "disabled"
			}
			reader.semanticReadFunc = func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
				calls++
				if private || p.AllSharedProjects == (mode == "disabled") {
					t.Fatal(p)
				}
				if mode == "timeout" {
					time.Sleep(40 * time.Millisecond)
				}
				page := wire.MemoryEntriesResult{Tagged: true, AllSharedProjects: p.AllSharedProjects && mode != "legacy", Entries: []wire.MemoryEntry{hit}}
				if mode == "pageSensitive" || mode == "pageMerged" || mode == "pageGeneration" {
					page.HasMore = true
					page.After = "next"
					if mode == "pageGeneration" {
						reader.generation++
					} else {
						modify()
					}
					return []wire.MemoryEntriesResult{page, {Tagged: true, AllSharedProjects: true}}
				}
				return []wire.MemoryEntriesResult{page}
			}
			search := NewWithSync(h, reader, WithWorkerCrossProjectSearch(enabled)).WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) {
				if mode == "noProject" {
					return task, ""
				}
				return task, "atlas"
			}, func(string, ...any) {})
			ctx := t.Context()
			if mode == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 25*time.Millisecond)
				defer cancel()
			}
			rows, status, _ := search(ctx, "browser gate")
			t.Logf("calls=%d flags=%d rows=%d status=%q", calls, flags, len(rows), status)
			if calls != 1 || (mode == "noProject") != (len(rows) > 0) {
				t.Errorf("unexpected release %v", rows)
			}
			if mode == "timeout" && status != "unavailable" {
				t.Error(status)
			}
		})
	}
}
