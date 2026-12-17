//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func seedOverlapTodo(t *testing.T, s *Service, f *fakeHub, title, notes, tab, cwd, match string) Todo {
	t.Helper()
	todo, err := s.createTodo(t.Context(), title, notes, "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", "previous", tab, cwd, "claude"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.dispatchMatch = match
	f.mu.Unlock()
	return todo
}

func TestDispatchReuseHighOverlapRequiresAChoice(t *testing.T) {
	for _, entry := range []string{"task_plan", "agent_start", "Start"} {
		t.Run(entry, func(t *testing.T) {
			s, f, _ := briefService(t, "Can you reproduce it with a rotated phone?")
			intent := "Reproduce the landscape login crash on a rotated phone"
			planArgs := briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward"})
			var planID string
			if entry == "Start" {
				got, refused := tool(t, s, "task_plan", planArgs)
				if planID = planIDRe.FindString(got); refused || planID == "" {
					t.Fatalf("waiting plan: %v %s", refused, got)
				}
			}
			todo := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "", "login", "/code/other-worktree", similarityReply)
			var got string
			var refused bool
			switch entry {
			case "task_plan":
				got, refused = tool(t, s, entry, planArgs)
			case "agent_start":
				got, refused = tool(t, s, entry, map[string]any{"machine": "box", "cwd": "/code/app", "prompt": intent, "worktree": map[string]string{"branch": "new-work"}})
			case "Start":
				if _, err := s.startPlan(t.Context(), planID, nil, false); err != nil {
					got, refused = err.Error(), true
				}
				if p, err := s.loadPlan(t.Context(), planID); err != nil || p.State != planOpen {
					t.Fatalf("plan did not stay open: %+v %v", p, err)
				}
			}
			if !refused || !strings.Contains(got, "high overlap") || !strings.Contains(got, todo.ID) ||
				!strings.Contains(got, "agent_send") || !strings.Contains(got, "continues") || !strings.Contains(got, "distinct_from") {
				t.Fatalf("expected all three choices for %s: %v %s", todo.ID, refused, got)
			}
			f.mu.Lock()
			worktrees := len(f.worktrees)
			f.mu.Unlock()
			if todoCount(s) != 1 || len(f.started()) != 0 || worktrees != 0 {
				t.Fatalf("refusal mutated dispatch state: todos=%d starts=%d worktrees=%d", todoCount(s), len(f.started()), worktrees)
			}
		})
	}
}

func TestDispatchReuseOverlapDistinctReasonSurvivesStart(t *testing.T) {
	s, f, _ := briefService(t, "Independently verify on a clean checkout")
	todo := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "", "login", "/code/app", similarityReply)
	reason, intent := "Independent validation on a clean checkout", "Reproduce the landscape login crash on another device"
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward",
		"distinct_from": []TaskDistinctFrom{{TodoID: todo.ID, Reason: reason}}}))
	id := planIDRe.FindString(got)
	if refused || id == "" {
		t.Fatalf("separate work did not get a plan: %v %s", refused, got)
	}
	p, err := s.startPlan(t.Context(), id, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if b, ok := s.briefOfTodo(p.Tasks[0].TodoID); !ok || len(b.DistinctFrom) != 1 || b.DistinctFrom[0].Reason != reason {
		t.Fatalf("separation reason missing from new brief: %+v", b.DistinctFrom)
	}
}

func TestDispatchReuseChecksOverlapWhenRequestNamesMultipleTodos(t *testing.T) {
	s, f, _ := briefService(t, "")
	old := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "", "login", "/code/app", similarityReply)
	other, err := s.createTodo(t.Context(), "Update the billing receipts", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	f.setItems(proto.Item{ID: "request", Role: "user", Kind: proto.KindText, Text: "Compare " + other.ID + " with " + old.ID + ", then reproduce the landscape login crash."})
	intent := "Reproduce the landscape login crash on a rotated phone"
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward"}))
	if !refused || !strings.Contains(got, old.ID) || !strings.Contains(got, "high overlap") {
		t.Fatalf("multiple references bypassed the reuse choice for %s: %v %s", old.ID, refused, got)
	}
	if todoCount(s) != 2 || len(f.started()) != 0 {
		t.Fatal("refused planning started new work")
	}
}

func TestDispatchChecklistReferenceIsNotScopeEvidence(t *testing.T) {
	s, f, _ := briefService(t, "Repair fallback card delivery")
	old := seedOverlapTodo(t, s, f, "Deploy the approved release batch", "Deployment checklist: include #19596 before switching the service", "deploy", "/code/deploy", `{"candidate":1,"proposed_evidence":"#19596","existing_evidence":"#19596"}`)
	f.setSessions("box", proto.Session{SessionID: "previous", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
	for _, declared := range []bool{false, true} {
		task := PlanTask{Title: "Repair fallback card delivery", Prompt: "Investigate missing fallback cards, related to #19596"}
		if declared {
			task.DistinctFrom = []TaskDistinctFrom{{TodoID: old.ID, Reason: "Different functional scope: card delivery repair versus deploying a release checklist"}}
		}
		if err := s.checkDispatchReuse(t.Context(), "conv1", task, nil); err != nil {
			t.Fatalf("declared=%v: checklist falsely blocked repair: %v", declared, err)
		}
	}
}

func TestSimilarDispatchUsesLauncherBudgetAndLogsFailureReason(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.hello.Models.AI = ai.Config{BaseURL: "http://127.0.0.1:1", APIKey: "test-key", Model: "relay-model"}
	s := newServiceOn(t, f, &downStore{memStore: &memStore{}})
	var logs logBuffer
	s.logf = logs.logf
	devs := &viaDevs{run: true, text: similarityReply}
	s.devs = devs
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti", Agent: "agy", API: "responses"}})
	cur := purposeOf(t, s, "inbox.triage")
	body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.anti","model":%q}`, cur.Revision, fmt.Sprintf("gemini-4-sim-%d", time.Now().UnixNano()))
	if r := modelRequest(s, "PATCH", "inbox.triage", body); r.Code != 200 {
		t.Fatalf("pick agy for inbox.triage: %d %s", r.Code, r.Body.String())
	}
	existing := Todo{ID: "todo-existing", Title: "Fix the landscape crash on login", Agents: []TodoAgent{{MachineID: "box", SessionID: "previous"}}}
	task := PlanTask{Title: "Reproduce the landscape login crash on a rotated phone", Prompt: "Reproduce the landscape login crash on a rotated phone"}
	if got, matched := s.similarDispatch(ctx, task, nil, []Todo{existing}); !matched || got.ID != existing.ID {
		t.Fatalf("similarDispatch matched=%v id=%q, want true %q", matched, got.ID, existing.ID)
	}
	devs.viaMu.Lock()
	run := devs.runs[0]
	devs.err = &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "model.run: no answer in 50s"}
	devs.viaMu.Unlock()
	if run.TimeoutMS <= 18_000 || run.TimeoutMS > 50_000 || run.Effort != "low" || !run.EffortOptional {
		t.Fatalf("agy run = %+v, want TimeoutMS in (18000,50000] and low/optional effort", run)
	}
	if planOverlapRefreshTimeout < dispatchmatch.SimilarityLauncherTimeout {
		t.Fatalf("planOverlapRefreshTimeout = %s, want >= %s", planOverlapRefreshTimeout, dispatchmatch.SimilarityLauncherTimeout)
	}
	if _, matched := s.similarDispatch(ctx, task, nil, []Todo{existing}); matched {
		t.Fatal("expected matched=false on model.run timeout")
	}
	if logged := logs.String(); !strings.Contains(logged, "dispatch reuse: similarity check unavailable:") || !strings.Contains(logged, context.DeadlineExceeded.Error()) {
		t.Fatalf("expected failure log with error reason, got %q", logged)
	}
}
