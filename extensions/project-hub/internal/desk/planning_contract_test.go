package desk

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
)

// TestDependenciesCompleteFalseBlocksAutoStartAndEdges verifies a task whose dependency set was
// filtered by permissions is displayed but cannot be auto-dispatched or have its edges rewritten.
func TestDependenciesCompleteFalseBlocksAutoStartAndEdges(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根节点"})
	id := do(t, d, "create", args{"title": "受限任务"})
	f.depsIncomplete = map[string]bool{id: true}

	report := legacyAdvance(t, d, false)
	if strings.Contains(report, `"launched":[`) && !strings.Contains(report, `"launched":[]`) {
		t.Fatalf("incomplete dependencies must not launch: %s", report)
	}
	if len(f.starts) != 0 {
		t.Fatalf("starts = %+v, want none", f.starts)
	}

	fail(t, d, "patch", args{"node": id, "after": root})
	for _, body := range f.patchBodies {
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Fatal(err)
		}
		if _, ok := sent["after"]; ok {
			t.Fatalf("dependency patch must not be sent when incomplete: %s", body)
		}
	}
	fail(t, d, "launch", args{"node": id, "machine": "lab", "session": "s1"})
}

// TestDateOnlyDueConvertsToEndOfDayInHubZone verifies a calendar day is sent as the last second of
// that day in the hub timezone, never as midnight (which would appear overdue from 00:00).
func TestDateOnlyDueConvertsToEndOfDayInHubZone(t *testing.T) {
	d, f := setup(t)
	id := do(t, d, "create", args{"title": "截止日"})
	do(t, d, "patch", args{"node": id, "due": "2026-12-29"})

	node := graph.Find(f.list, id)
	if node == nil || node.DueAt == nil {
		t.Fatalf("due not stored: %+v", node)
	}
	want := time.Date(2026, 12, 29, 23, 59, 59, 0, time.UTC)
	if !node.DueAt.Equal(want) {
		t.Fatalf("due_at = %s, want %s", node.DueAt.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	var last map[string]any
	if len(f.patchBodies) == 0 {
		t.Fatal("missing patch body")
	}
	if err := json.Unmarshal(f.patchBodies[len(f.patchBodies)-1], &last); err != nil {
		t.Fatal(err)
	}
	if last["due_at"] != "2026-12-29T23:59:59Z" {
		t.Fatalf("due_at body = %v", last["due_at"])
	}
	if _, ok := last["due_date"]; ok {
		t.Fatalf("core task patch must not send due_date: %v", last)
	}
}

// TestNarrowReceiptDoesNotWipePlanning verifies a narrow TaskWritten receipt only merges the fields
// the patch changed and preserves the dependency/agent projection in memory.
func TestNarrowReceiptDoesNotWipePlanning(t *testing.T) {
	d, f := setup(t)
	f.list = append(f.list, ext.Todo{
		ID: "n1", Title: "节点", Project: "a", Notes: "说明", After: []string{"p1"},
		Agents: []ext.TodoAgent{{MachineID: "m", SessionID: "s"}},
	})
	must(t, d.with(t.Context(), true, func(o *op) error {
		if err := o.load(); err != nil {
			return err
		}
		title := "新标题"
		target, err := o.patch("n1", ext.UpdateTodoRequest{Title: &title})
		if err != nil {
			return err
		}
		if len(target.After) != 1 || target.After[0] != "p1" {
			t.Fatalf("After wiped by narrow receipt: %+v", target.After)
		}
		if target.Notes != "说明" || len(target.Agents) != 1 {
			t.Fatalf("planning fields wiped: notes=%q agents=%d", target.Notes, len(target.Agents))
		}
		return nil
	}))
}

// TestDependencyPatchReReadAndSendsVersion verifies the dependency mutation re-reads the row and
// sends expected_version from the detail revision.
func TestDependencyPatchReReadAndSendsVersion(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根"})
	id := do(t, d, "create", args{"title": "依赖节点"})
	do(t, d, "patch", args{"node": id, "after": root})

	var body map[string]any
	found := false
	for _, raw := range f.patchBodies {
		var sent map[string]any
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Fatal(err)
		}
		if _, ok := sent["after"]; ok {
			body = sent
			found = true
		}
	}
	if !found {
		t.Fatalf("no dependency patch body: %v", f.patchBodies)
	}
	if body["expected_version"] == nil {
		t.Fatalf("expected_version missing: %v", body)
	}
}
