//go:build !assistant_shard || assistant_task

package assistant

import (
	"strings"
	"testing"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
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

// Two differently titled tasks from the same originating user message are separate work and both dispatch.
func TestSameMessageDifferentTitlesBothDispatch(t *testing.T) {
	s, f, _ := briefService(t, "Continue the original work")
	todo := mustCreateTodo(t, t.Context(), s, "Fix the landscape crash", "")
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", "sess-same-msg", "Fix the landscape crash", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "sess-same-msg", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
	orig := briefs.BriefRequest{Text: "Continue the original work", Conversation: "conv1", MessageID: "owner-turn"}
	f.setItems(proto.Item{ID: orig.MessageID, Role: "user", Kind: proto.KindText, Text: orig.Text})
	s.briefFor(t.Context(), briefs.BriefRecord{Request: &orig, StartedBy: briefs.ByOwner}, todo, nil, 0)
	for _, title := range []string{"Investigate the crash", "Patch the fix and test it"} {
		got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
			"title": title, "prompt": title, "owner_step": "outward",
		}))
		if refused {
			t.Fatalf("different title from same message must dispatch: %s", got)
		}
	}
}

// One inbox item split into investigation and fix tasks is normal and both dispatch.
func TestSameInboxDifferentTitlesBothDispatch(t *testing.T) {
	s, f, _ := briefService(t, "")
	todo := mustCreateTodo(t, t.Context(), s, "Fix the landscape crash", "")
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", "sess-inbox", "Fix the landscape crash", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "sess-inbox", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
	item := taskInboxItem(t, s, "example:dispatch-simplify", "server", "conv1")
	bookEditRow(s, todo.ID, func(t *todobook.Todo) { t.InboxItem = item.ID })
	for _, title := range []string{"Triage the inbox report", "Fix the reported crash"} {
		got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
			"title": title, "prompt": title, "inbox_item": item.ID, "owner_step": "outward",
		}))
		if refused {
			t.Fatalf("different task from same inbox item must dispatch: %s", got)
		}
	}
}

// agent_start fills the resolved title/machine/cwd into the duplicate check: a running same-title Agent in the
// same directory returns its entry, while a missing title, a different directory or the same to-do itself do not block.
func TestAgentStartDuplicateGateUsesResolvedIdentity(t *testing.T) {
	linkRunning := func(s *Service, f *fakeHub, id, session, title, cwd string) {
		t.Helper()
		if err := s.linkTodoAgent(t.Context(), id, "box", session, title, cwd, "claude"); err != nil {
			t.Fatal(err)
		}
		f.setSessions("box", proto.Session{SessionID: session, MachineID: "box", Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking, Cwd: cwd})
	}
	args := func(todoID, cwd, branch string) map[string]any {
		m := map[string]any{"machine": "box", "cwd": cwd, "prompt": "Fix the login crash"}
		if todoID != "" {
			m["todo_id"] = todoID
		}
		if branch != "" {
			m["worktree"] = map[string]string{"branch": branch}
		}
		return m
	}

	t.Run("same title and directory blocks before the worktree switch", func(t *testing.T) {
		s, f, _ := briefService(t, "")
		running := mustCreateTodo(t, t.Context(), s, "Fix login crash", "")
		linkRunning(s, f, running.ID, "sess-running", "Fix login crash", "/code/app")
		target := mustCreateTodo(t, t.Context(), s, "Fix login crash", "")
		got, refused := tool(t, s, "agent_start", args(target.ID, "/code/app", "new-work"))
		if !refused || !strings.Contains(got, running.ID) || !strings.Contains(got, "Nothing was dispatched") {
			t.Fatalf("expected the running duplicate entry: refused=%v %s", refused, got)
		}
	})

	t.Run("no resolved title is hint only", func(t *testing.T) {
		s, f, _ := briefService(t, "")
		running := mustCreateTodo(t, t.Context(), s, "Fix login crash", "")
		linkRunning(s, f, running.ID, "sess-no-title", "Fix login crash", "/code/app")
		got, refused := tool(t, s, "agent_start", args("", "/code/app", ""))
		if refused || strings.Contains(got, "existing to-do") {
			t.Fatalf("agent_start without a resolved title must not block: refused=%v %s", refused, got)
		}
	})

	t.Run("different directory starts", func(t *testing.T) {
		s, f, _ := briefService(t, "")
		running := mustCreateTodo(t, t.Context(), s, "Fix login crash", "")
		linkRunning(s, f, running.ID, "sess-other-dir", "Fix login crash", "/code/app")
		target := mustCreateTodo(t, t.Context(), s, "Fix login crash", "")
		got, refused := tool(t, s, "agent_start", args(target.ID, "/code/other", ""))
		if refused || strings.Contains(got, "Nothing was dispatched") {
			t.Fatalf("different directory must not block: refused=%v %s", refused, got)
		}
	})

	t.Run("continuing the same todo is not its own duplicate", func(t *testing.T) {
		s, f, _ := briefService(t, "")
		target := mustCreateTodo(t, t.Context(), s, "Fix login crash", "")
		linkRunning(s, f, target.ID, "sess-self", "Fix login crash", "/code/app")
		got, refused := tool(t, s, "agent_start", args(target.ID, "/code/app", ""))
		if refused && strings.Contains(got, target.ID) && strings.Contains(got, "matches this request") {
			t.Fatalf("the to-do must not be blocked by its own Agent: %s", got)
		}
	})
}
