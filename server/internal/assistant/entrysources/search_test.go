package entrysources

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

type searchReader struct {
	generation uint64
	read       func(context.Context, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
}

func (*searchReader) PrimaryMemoryConfigured() bool     { return true }
func (r *searchReader) MemorySourcesGeneration() uint64 { return r.generation }
func (r *searchReader) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	return r.read(ctx, p)
}

func searchPort(r *searchReader) RecallPort {
	return NewRecallPort(nil, nil, r.MemorySourcesGeneration, func(_ context.Context, req RecallRequest, src RecallSources) RecallResult {
		entries, sensitive := memoryapp.SelectRecall(src.Ledger(), src.Extension(), req.Assembly(), fixedRecallLedgerUse, fixedRecallExtensionUse, fixedRecallUsage)
		return NewRecallResult(entries, sensitive)
	}, nil)
}

func searchRows(entries ...wire.MemoryEntry) []extmgr.MemorySourceRead {
	return []extmgr.MemorySourceRead{{Extension: "sample-memory", Contribution: "notes", Dataset: "sample", SceneMatched: true,
		Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}}}}
}

func searchAssembly(scene memoryapp.Scene, space, project, task, role string) memoryapp.Assembly {
	const query = "fruit preserving"
	return memoryapp.NewAssembly(scene.WithQuery(query), memoryapp.RoleRecall, query).
		WithSource(space, true, nil, false).
		WithMemory(true, memoryapp.CurrentPlace(memoryapp.SystemPersona, space, project, task), role == "main", role, time.Now(), "English", nil)
}

func TestPrimarySearchRecallScopeAndBudget(t *testing.T) {
	const budget = 170
	row := func(id, text string, rank int) wire.MemoryEntry {
		return wire.MemoryEntry{ID: id, Text: text, Status: "active", OriginSpace: "studio", Rank: rank, SourceRef: "projects/jam/agent-notes.md"}
	}
	otherSpace := row("other-space", "separate archive", 100)
	otherSpace.OriginSpace = "elsewhere"
	sensitive := row("sensitive", "sensitive archive", 90)
	sensitive.Categories = []string{"finance"}
	ownerOnly := row("owner", "owner-only memory", 80)
	ownerOnly.Who = &wire.MemoryWho{Mode: "limited", Executors: []string{"main"}}
	otherTask := row("other-task", "another task's memory", 70)
	otherTask.Where = &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "task", ID: "todo-b"}}}
	correct := row("correct", "Use pectin when making jam.", 60)
	correct.Where = &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "task", ID: "todo-a"}}}
	otherProject := row("other-project", "another project's notes", 50)
	otherProject.SourceRef = "projects/other/agent-notes.md"
	otherProject.Subjects = []string{"project:other"}
	// The serialized body exceeds the budget even after source filtering.
	over := row("large", strings.Repeat("<", 60), 110)
	r := &searchReader{read: func(_ context.Context, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
		if p.Space != "studio" || strings.Join(p.Projects, ",") != "jam" || p.Query != "fruit preserving" {
			t.Fatalf("wrong recall scene: %+v", p)
		}
		return searchRows(otherSpace, sensitive, ownerOnly, otherTask, correct, otherProject, over)
	}}
	a := searchAssembly(memoryapp.NewScene("studio", "work", []string{"jam"}, "track").ForTask(), "studio", "jam", "todo-a", "worker")
	allowed := func(ref string) bool { return ref == correct.SourceRef }
	task := Search(t.Context(), r, searchPort(r), RecallSceneTask(), a, 5, budget, allowed)
	encoded, err := json.Marshal(task)
	if err != nil || len(encoded) > budget || len(task) != 1 || task[0].Engine != "sample-memory" ||
		task[0].ID != "memory-extension:sample-memory/notes/sample/correct" || !strings.HasPrefix(task[0].Text, correct.Text) {
		t.Fatalf("task matches: %s (%d bytes)", encoded, len(encoded))
	}
	worker := Search(t.Context(), r, searchPort(r), RecallSceneWorker(), a, 5, budget, allowed)
	if len(worker) != 1 || worker[0].Path != correct.SourceRef || worker[0].Text != "" || worker[0].ID != "" {
		t.Fatalf("worker results: %+v", worker)
	}
}

func TestPrimarySearchRecallNoSemanticFallback(t *testing.T) {
	for _, state := range []string{"absent", "unavailable", "timeout", "unfiltered", "unclassified", "invalid scope", "revoked"} {
		t.Run(state, func(t *testing.T) {
			a := searchAssembly(memoryapp.NewScene("", "", nil, ""), "", "", "", "main")
			r := &searchReader{}
			r.read = func(ctx context.Context, _ wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
				rows := searchRows(wire.MemoryEntry{ID: "preserve", Status: "active", Text: "Use pectin when making jam."})
				switch state {
				case "absent":
					return nil
				case "unavailable":
					return []extmgr.MemorySourceRead{{Err: errors.New("unavailable")}}
				case "timeout":
					<-ctx.Done()
				case "unfiltered":
					rows[0].SceneMatched = false
				case "unclassified":
					rows[0].Pages[0].Tagged = false
				case "invalid scope":
					rows[0].Drops = map[string]int{"where/invalid": 1}
				case "revoked":
					r.generation++
				}
				return rows
			}
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			got := Search(ctx, r, searchPort(r), RecallSceneMain(), a, 5, 3072, func(string) bool { return true })
			if len(got) != 0 {
				t.Fatalf("%s returned semantic results: %+v", state, got)
			}
		})
	}
}

func TestPrimarySearchRecallRejectsDifferentProjectReference(t *testing.T) {
	a := searchAssembly(memoryapp.NewScene("", "", []string{"jam"}, "").ForTask(), "", "jam", "todo-a", "worker")
	r := &searchReader{read: func(context.Context, wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
		return searchRows(wire.MemoryEntry{ID: "other", Status: "active", Text: "Unrelated project", SourceRef: "projects/other/agent-notes.md"})
	}}
	if got := Search(t.Context(), r, searchPort(r), RecallSceneWorker(), a, 5, 3072, func(string) bool { return true }); len(got) != 0 {
		t.Fatalf("non-task project passed: %+v", got)
	}
}

func TestPrimarySearchRecallExcludesTaskFromOwnerHTTPScene(t *testing.T) {
	a := searchAssembly(memoryapp.NewScene("", "", nil, ""), "", "", "", "main")
	r := &searchReader{read: func(context.Context, wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
		return searchRows(wire.MemoryEntry{ID: "task", Status: "active", Text: "Scoped to a task", Where: &wire.MemoryWhere{
			Mode: string(proto.AssistantEntryApplicabilityLimited), Places: []wire.MemoryPlaceRef{{Kind: "task", ID: "todo-a"}},
		}})
	}}
	if got := Search(t.Context(), r, searchPort(r), RecallSceneMain(), a, 5, 3072, func(string) bool { return true }); len(got) != 0 {
		t.Fatalf("task memory passed without a task binding: %+v", got)
	}
}

func TestPrimarySearchRevalidatesWorkerBinding(t *testing.T) {
	for _, state := range []string{"stable", "unknown caller", "restricted space", "unlinked", "relinked", "project changed", "revoked"} {
		t.Run(state, func(t *testing.T) {
			reads := 0
			r := &searchReader{read: func(ctx context.Context, _ wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
				reads++
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > MemorySceneTimeout {
					t.Fatal("primary search has no bounded deadline")
				}
				return searchRows(wire.MemoryEntry{ID: "rule", Status: "active", Text: "Use pectin.", OriginSpace: "studio", SourceRef: "projects/jam/agent-notes.md"})
			}}
			got := SearchPrimary(t.Context(), r, searchPort(r), "worker-chat", true, 5, 3072, func(string) bool { return true },
				func(context.Context) (string, bool) { return "studio", state != "unknown caller" },
				func(context.Context, string) ([]string, bool) {
					if state == "restricted space" {
						return []string{"finance"}, true
					}
					return nil, true
				},
				func(context.Context) (string, string, bool) {
					if reads > 0 {
						switch state {
						case "relinked":
							return "todo-b", "jam", true
						case "project changed":
							return "todo-a", "other", true
						case "revoked":
							return "todo-a", "jam", false
						}
					}
					return "todo-a", "jam", state != "unlinked"
				},
				func(_ context.Context, space, role, taskID, project string) (RecallScene, memoryapp.Assembly) {
					scene := memoryapp.NewScene(space, "work", []string{project}, "track").ForTask()
					return RecallSceneWorker(), searchAssembly(scene, space, project, taskID, role)
				})
			wantReads, wantMatches := 1, 0
			switch state {
			case "stable":
				wantMatches = 1
			case "unknown caller", "restricted space", "unlinked":
				wantReads = 0
			}
			if reads != wantReads || len(got) != wantMatches {
				t.Fatalf("read %d times, got %+v; want %d reads and %d matches", reads, got, wantReads, wantMatches)
			}
		})
	}
}
