package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRelateAtShortCircuitMatchesFullSemantics(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	doneAt := now.Add(-30 * 24 * time.Hour)
	list := make([]Facts, 100)
	for i := range list {
		list[i] = Facts{
			ID:        "todo_" + string(rune('a'+i%26)) + "_" + time.Duration(i).String(),
			Title:     "Closed task",
			CreatedAt: doneAt.Add(-time.Hour),
			UpdatedAt: doneAt,
			DoneAt:    &doneAt,
		}
	}
	// No failed starts, no PartOf, no parked interactions: relateAt returns without unnecessary work.
	related := relateAt(list, now)
	if len(related) != len(list) {
		t.Fatalf("len = %d, want %d", len(related), len(list))
	}
	if targets := SupersededTargetsAt(list, now); len(targets) != 0 {
		t.Fatalf("SupersededTargetsAt = %v, want empty", targets)
	}
	var visited int
	VisitReadRows(list, now, false, func(i int, view assistantwire.TodoSummary, _ *assistantwire.TodoWait, _ string, _ assistantwire.TodoBlockerID) {
		if view.Phase != assistantwire.TodoPhaseDone {
			t.Fatalf("row %d phase = %q, want done", i, view.Phase)
		}
		visited++
	}, nil)
	if visited != len(list) {
		t.Fatalf("visited = %d, want %d", visited, len(list))
	}

	// With a failed start + replacement + child step, full relation still resolves both.
	parent := Facts{ID: "parent", Title: "Parent task", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour)}
	child := Facts{ID: "child", Title: "Child step", PartOf: "parent", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute), DoneAt: &doneAt}
	failed := Facts{ID: "failed", Title: "Deploy release #4242", StartError: "boom", CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)}
	cover := Facts{ID: "cover", Title: "Deploy release #4242", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour)}
	rel := relateAt([]Facts{parent, child, failed, cover}, now)
	if len(rel[0].Steps) != 1 || rel[0].Steps[0].ID != "child" {
		t.Fatalf("parent steps = %+v, want [child]", rel[0].Steps)
	}
	if !rel[2].Superseded || rel[2].SupersededBy != "cover" {
		t.Fatalf("failed start not superseded: %+v", rel[2])
	}
}
