//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestDispatchReuseRechecksSavedPlanAtStart(t *testing.T) {
	s, f, _ := briefService(t, "")
	todo := mustCreateTodo(t, t.Context(), s, "Existing investigation", "")
	orig := briefs.BriefRequest{Text: "Continue related work", Conversation: "conv1", MessageID: "owner-turn"}
	f.setItems(proto.Item{ID: orig.MessageID, Role: "user", Kind: proto.KindText, Text: orig.Text})
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
		"title": "Existing investigation", "owner_step": "outward",
	}))
	if refused {
		t.Fatalf("plan failed before the binding: %s", got)
	}
	fields := strings.Fields(got)
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "plan_") {
		t.Fatalf("no waiting plan: %s", got)
	}
	id := fields[1]
	// The Agent starts after the plan is saved: Start rechecks the saved plan against the live Agent.
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", "sess-running", "Existing investigation", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "sess-running", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
	s.briefFor(t.Context(), briefs.BriefRecord{Request: &orig, StartedBy: briefs.ByOwner}, todo, nil, 0)
	// The same request and title is the same launch operation: Start returns the original task entry
	// (auto-covered) instead of starting a second Agent.
	if _, err := s.startPlan(t.Context(), id, nil, false); err != nil && !errors.Is(err, errPlanNotOpen) {
		t.Fatalf("Start replay failed: %v", err)
	}
	if n := todoCount(s); n != 1 || len(f.started()) != 0 {
		t.Fatalf("Start changed state: todos=%d starts=%d", n, len(f.started()))
	}
	p, err := s.loadPlan(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != planDismissed {
		t.Fatalf("replayed plan should be dismissed as covered, got state=%s tasks=%+v", p.State, p.Tasks)
	}
	if len(p.Tasks) != 1 || p.Tasks[0].CoveredBy == nil || p.Tasks[0].CoveredBy.TodoID != wireids.TodoID(todo.ID) {
		t.Fatalf("task was not attributed to the original to-do: %+v", p.Tasks)
	}
}

func TestDispatchReuseAllowsSeparateWorkAndKeepsReason(t *testing.T) {
	s, f, _ := briefService(t, "")
	todo := mustCreateTodo(t, t.Context(), s, "Existing investigation", "")
	f.setItems(proto.Item{ID: "separate", TS: time.Now(), Role: "user", Kind: proto.KindText, Text: "Independently verify " + todo.ID})
	reason := "Independent validation in a separate checkout"
	got, refused := tool(t, s, "agent_start", map[string]any{"machine": "box", "cwd": "/code/app", "prompt": "Verify the integration",
		"distinct_from": []briefs.TaskDistinctFrom{{TodoID: todo.ID, Reason: reason}}})
	if refused {
		t.Fatalf("separate work was refused: %s", got)
	}
	for _, candidate := range s.todos.todos {
		if candidate.ID != todo.ID {
			b, _ := s.tbriefs.OfTodo(s, candidate.ID)
			if len(b.DistinctFrom) == 1 && b.DistinctFrom[0].Reason == reason {
				return
			}
		}
	}
	t.Fatalf("separate reason was not retained: %s", got)
}

// A bare distinct_from reason must not waive the read-only scope gate (#29999). Only the owner Start carrying the
// explicit override wording may pass a read-only investigation into a writable follow-up.
func TestDispatchReuseDistinctFromDoesNotBypassReadonlyGate(t *testing.T) {
	s, _, _ := briefService(t, "")
	old := mustCreateTodo(t, t.Context(), s, "Read-only investigation", "")
	setStage(s, old.ID, stages.TodoStage{Readonly: true})

	cur, ok := s.todoNow(old.ID)
	if !ok {
		t.Fatal("todo missing")
	}
	task := PlanTask{Title: "Implement the fix", Readonly: false,
		DistinctFrom: []briefs.TaskDistinctFrom{{TodoID: old.ID, Reason: "read-only vs code changes"}}}

	// Planning keeps the #18725 contract: a distinct declaration may draw the writable follow-up plan.
	if err := s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, cur, false, "", false, false, false, true); err != nil {
		t.Fatalf("planning should allow a distinct_from separation: %v", err)
	}

	// Execution/Start: the declaration is covered, but the stronger readonly gate still refuses.
	err := s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, cur, false, "", true, false, true, true)
	var overlap dispatchOverlap
	if !errors.As(err, &overlap) || overlap.todoID != old.ID || !overlap.hardIdentity {
		t.Fatalf("bare distinct_from bypassed the readonly gate at start: %v", err)
	}

	// A parked historical investigation may be separated with a normal reason even though it remains open.
	s.todos.mu.Lock()
	s.todos.todos[old.ID].Supervision = &Supervision{State: todobook.ReviewParked, Reviews: []TaskReview{{Verdict: todobook.ReviewParked}}}
	s.todos.mu.Unlock()
	parked, ok := s.todoNow(old.ID)
	if !ok {
		t.Fatal("parked todo missing")
	}
	if err := s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, parked, false, "", true, false, true, true); err != nil {
		t.Fatalf("parked historical read-only todo with distinct_from should pass: %v", err)
	}

	// Quoting the internal override wording is still refused without an owner Start.
	task.DistinctFrom[0].Reason = ownerOverlapOverrideReason
	err = s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, parked, false, "", false, false, true, true)
	if !errors.As(err, &overlap) || overlap.todoID != old.ID {
		t.Fatalf("parked readonly todo accepted spoofed override wording: %v", err)
	}

	// The owner Start override wording is the one explicit escape.
	ownerCtx := context.WithValue(t.Context(), ownerStartKey{}, true)
	if err := s.checkMatchedDispatchReuseAt(ownerCtx, "conv1", 0, task, parked, false, "", false, false, true, true); err != nil {
		t.Fatalf("owner Start override should pass: %v", err)
	}

	// A writable task that stays read-only does not hit the mismatch gate.
	task.Readonly = true
	if err := s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, parked, false, "", false, false, true, true); err != nil {
		t.Fatalf("same read-only scope should not refuse: %v", err)
	}
}

func TestDispatchReuseLeavesWeakMatchesAdvisory(t *testing.T) {
	s, f, _ := briefService(t, "Check the same project for a different regression")
	old := mustCreateTodo(t, t.Context(), s, "Fix the login crash", "")
	if err := s.linkTodoAgent(t.Context(), old.ID, "box", "01a20000-0000-7000-8000-000000000009", "login", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"title": "Check a separate payment regression"}))
	if refused {
		t.Fatalf("same directory blocked separate work: %s", got)
	}
	if len(f.started()) == 0 && !strings.Contains(got, "Queued") && !strings.Contains(got, "Start") {
		t.Fatalf("separate work did not get a plan: %s", got)
	}
}
