//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func seedReadonlyOverlapTodo(t *testing.T, s *Service, id, title string, done bool) Todo {
	t.Helper()
	todo, err := s.createTaskTodoAs(t.Context(), id, title, "Read-only investigation", "conv1", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	mustDo(t, s.linkTodoAgent(t.Context(), id, "box", "sess-"+id, title, "/code/app", "claude"))
	s.fakeHubForOverlapTest(t).setSessions("box", proto.Session{
		SessionID: "sess-" + id, MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking,
	})
	if err := s.store().PutSetting(t.Context(), db.TodoStagesKey, map[string]any{id: map[string]any{"readonly": true}}); err != nil {
		t.Fatal(err)
	}
	s.tasks.stageBook.Store(nil)
	if done {
		at := time.Now().UTC()
		s.todos.mu.Lock()
		cur := s.todos.todos[id]
		cur.DoneAt = &at
		s.todos.mu.Unlock()
		s.fakeHubForOverlapTest(t).setSessions("box", proto.Session{
			SessionID: "sess-" + id, MachineID: "box", Status: proto.StatusDone, State: proto.StateIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, StopCause: proto.StopTaskCompleted},
		})
		todo, _ = s.todoNow(id)
	}
	return todo
}

// fakeHubForOverlapTest returns the fake hub installed by newQuietService. The helper keeps fixture setup concise
// while the test itself owns the service lifecycle.
func (s *Service) fakeHubForOverlapTest(t *testing.T) *fakeHub {
	t.Helper()
	hub, ok := s.currentHub().(*fakeHub)
	if !ok {
		t.Fatalf("test hub = %T, want *fakeHub", s.currentHub())
	}
	return hub
}

func readonlyPreviewPlan(id string, task PlanTask) *TaskPlan {
	task.Machine = "box"
	task.Cwd = "/code/app"
	task.Prompt = "Implement the independently reviewed change"
	task.DoneWhen = []string{"Change verified"}
	return &TaskPlan{ID: id, Conversation: "conv1", State: planOpen, CreatedAt: time.Now().UTC(), Tasks: []PlanTask{task}}
}

func TestPlanReadonlyPreviewKeepsOpenGateSuspected(t *testing.T) {
	s, _ := newQuietServiceOn(t, &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
	ctx := t.Context()
	existing := seedReadonlyOverlapTodo(t, s, "todo_ro_open", "Investigate parser behavior", false)
	task := PlanTask{
		Title: "Implement parser behavior", Readonly: false,
		DistinctFrom: []briefs.TaskDistinctFrom{{TodoID: existing.ID, Reason: "Separate implementation work"}},
	}
	p := readonlyPreviewPlan("plan_ro_open", task)

	// An explicit request token is deterministic even when the proposed title differs from the investigation.
	p.Tasks[0].Brief = &briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Request: &briefs.BriefRequest{
		Conversation: "conv1", MessageID: "msg_owner", Text: "Implement the follow-up to " + existing.ID,
	}}}
	overlaps := s.planOverlaps(ctx, p)
	if len(overlaps) != 1 || overlaps[0].TodoID != wireids.TodoID(existing.ID) ||
		overlaps[0].Certainty != assistantwire.PlanOverlapCertaintySuspected {
		t.Fatalf("open read-only preview = %+v, want one suspected overlap", overlaps)
	}
	if match := s.deterministicTaskOverlap(ctx, p.Conversation, p.ID, 0, p.Tasks[0], s.overlapCandidateTodos(ctx), p.CreatedAt); match == nil ||
		match.overlap.Certainty != assistantwire.PlanOverlapCertaintySuspected {
		t.Fatalf("deterministic match = %+v, want suspected", match)
	}

	mustDo(t, s.savePlan(ctx, p))
	s.reconcileOpenPlansForTodo(ctx, existing)
	current, err := s.loadPlan(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Tasks[0].Skipped || current.Tasks[0].CoveredBy != nil {
		t.Fatalf("suspected read-only overlap was auto-covered: %+v", current.Tasks[0])
	}

	err = s.checkDispatchReuseAt(ctx, p.Conversation, p.ID, 0, p.Tasks[0], p.Tasks[0].Brief.Request, true)
	var ov dispatchOverlap
	if !errors.As(err, &ov) || ov.todoID != existing.ID {
		t.Fatalf("plain Start gate = %v, want read-only conflict for %s", err, existing.ID)
	}
	if _, _, err := s.resolvePlanStartOverlaps(ctx, p, planOpen, nil, planStartOptions{}); err == nil {
		t.Fatal("plain owner-free resolution unexpectedly passed")
	}
}

func TestPlanReadonlyPreviewPreservesClosedAndParkedSeparation(t *testing.T) {
	t.Run("closed with distinct declaration remains clear", func(t *testing.T) {
		s, _ := newQuietServiceOn(t, &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
		existing := seedReadonlyOverlapTodo(t, s, "todo_ro_closed", "Audit cache behavior", true)
		task := PlanTask{Title: "Implement cache cleanup", Readonly: false,
			DistinctFrom: []briefs.TaskDistinctFrom{{TodoID: existing.ID, Reason: "Separate approved implementation"}}}
		p := readonlyPreviewPlan("plan_ro_closed", task)
		if got := s.planOverlaps(t.Context(), p); len(got) != 0 {
			t.Fatalf("closed read-only follow-up overlaps = %+v, want none", got)
		}
		if err := s.checkDispatchReuseAt(ownerStart(t.Context()), p.Conversation, p.ID, 0, p.Tasks[0], nil, true); err != nil {
			t.Fatalf("owner Start should accept closed distinct_from: %v", err)
		}
	})

	t.Run("parked with ordinary reason remains clear", func(t *testing.T) {
		s, _ := newQuietServiceOn(t, &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
		existing := seedReadonlyOverlapTodo(t, s, "todo_ro_parked", "Investigate flaky test", false)
		s.todos.mu.Lock()
		s.todos.todos[existing.ID].Supervision = &Supervision{State: todobook.ReviewParked, Reviews: []TaskReview{{Verdict: todobook.ReviewParked}}}
		s.todos.mu.Unlock()
		existing, _ = s.todoNow(existing.ID)
		task := PlanTask{Title: "Fix flaky test", Readonly: false,
			DistinctFrom: []briefs.TaskDistinctFrom{{TodoID: existing.ID, Reason: "Separate fix from parked investigation"}}}
		p := readonlyPreviewPlan("plan_ro_parked", task)
		if got := s.planOverlaps(t.Context(), p); len(got) != 0 {
			t.Fatalf("parked read-only follow-up overlaps = %+v, want none", got)
		}
	})
}

func TestPlanStartOverlapPublishesChangedCache(t *testing.T) {
	s, f := newQuietServiceOn(t, &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
	existing := seedReadonlyOverlapTodo(t, s, "todo_ro_broadcast", "Investigate event delivery", false)
	task := PlanTask{Title: "Investigate event delivery", Readonly: false,
		DistinctFrom: []briefs.TaskDistinctFrom{{TodoID: existing.ID, Reason: "Separate implementation"}}}
	p := readonlyPreviewPlan("plan_ro_broadcast", task)
	mustDo(t, s.savePlan(t.Context(), p))
	f.mu.Lock()
	before := len(f.eventMessages)
	f.mu.Unlock()

	_, _, err := s.resolvePlanStartOverlaps(t.Context(), p, planOpen, nil, planStartOptions{
		permissions: []assistantwire.TaskPermissionPreview{{Effective: proto.ModeBypass}},
	})
	if err == nil {
		t.Fatal("expected plan_overlap error")
	}
	f.mu.Lock()
	messages := slices.Clone(f.eventMessages[before:])
	f.mu.Unlock()
	found := false
	for _, raw := range messages {
		var event assistantwire.TaskPlanEvent[*TaskPlan]
		if json.Unmarshal(raw, &event) != nil || event.Type != assistantwire.TaskPlanChanged || event.Plan == nil || event.Plan.ID != p.ID {
			continue
		}
		if event.Plan.Start != nil && len(event.Plan.Start.Overlaps) == 1 &&
			event.Plan.Start.Overlaps[0].Certainty == assistantwire.PlanOverlapCertaintySuspected {
			found = true
		}
	}
	if !found {
		t.Fatalf("no task_plan broadcast carried the new suspected overlap after 409: %d messages", len(messages))
	}
}

type lateRepoBindingStore struct {
	*fakeRepoDupStore
	todoID string
	link   string
	reads  int
}

func (s *lateRepoBindingStore) TodoRepositories(ctx context.Context, id string) (repository.TaskSet, error) {
	set, err := s.fakeRepoDupStore.TodoRepositories(ctx, id)
	if err == nil && id == s.todoID {
		s.reads++
		if s.reads == 1 {
			s.links[id] = []string{s.link}
		}
	}
	return set, err
}
