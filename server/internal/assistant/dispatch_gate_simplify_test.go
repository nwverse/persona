//go:build !assistant_shard || assistant_task

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An exact title match against a running Agent in a different working scope is only a receipt hint: the new task
// dispatches independently.
func TestSameTitleDifferentScopeDispatchesWithHint(t *testing.T) {
	s, f, _ := briefService(t, "")
	old := mustCreateTodo(t, t.Context(), s, "Fix the login crash", "")
	if err := s.linkTodoAgent(t.Context(), old.ID, "box", "sess-working", "Fix the login crash", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "sess-working", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})

	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
		"title": "Fix the login crash", "prompt": "Fix the same crash in another checkout",
		"readonly": false, "cwd": "/code/other-repo",
	}))
	if refused {
		t.Fatalf("different scope must dispatch despite the same title: %s", got)
	}
	if !strings.Contains(got, "Possible duplicates") || !strings.Contains(got, old.ID) {
		t.Fatalf("receipt should hint at the existing task: %s", got)
	}
}

// The same origin/title/scope with a live Agent still points at the original task instead of starting a duplicate.
func TestSameOriginTitleScopeRunningReturnsEntry(t *testing.T) {
	s, f, _ := briefService(t, "")
	old := mustCreateTodo(t, t.Context(), s, "Fix the login crash", "")
	if err := s.linkTodoAgent(t.Context(), old.ID, "box", "sess-working", "Fix the login crash", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "sess-working", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})

	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
		"title": "Fix the login crash", "prompt": "Fix it again in the same checkout", "readonly": false,
	}))
	if !refused || !strings.Contains(got, old.ID) || strings.Contains(got, "distinct_from") {
		t.Fatalf("expected the existing-task entry without a distinct_from requirement: refused=%v %s", refused, got)
	}
}

// Missing acceptance criteria and goal never block planning; the receipt carries the open-acceptance hint.
func TestMissingBriefFieldsDispatchWithHint(t *testing.T) {
	s, _, _ := briefService(t, "")
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
		"readonly": false, "done_when": nil, "goal": nil,
	}))
	if refused {
		t.Fatalf("missing brief fields must not refuse: %s", got)
	}
	if !strings.Contains(got, "without done_when criteria") {
		t.Fatalf("expected the open-acceptance hint: %s", got)
	}
}

// A continuation without continues_why gets the generic default instead of a refusal.
func TestContinuesWhyDefaults(t *testing.T) {
	task := PlanTask{Continues: "todo_prev", ContinuesWhy: ""}
	if _, err := briefRequiredForPolicy(&task); err != nil {
		t.Fatal(err)
	}
	if task.ContinuesWhy != "continuation" {
		t.Fatalf("ContinuesWhy = %q, want continuation", task.ContinuesWhy)
	}
	// Supplied reasons are preserved.
	task = PlanTask{Continues: "todo_prev", ContinuesWhy: "previous tab died"}
	if _, err := briefRequiredForPolicy(&task); err != nil || task.ContinuesWhy != "previous tab died" {
		t.Fatalf("supplied reason changed: err=%v %q", err, task.ContinuesWhy)
	}
}
