//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace/boardtest"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func buildTodoBoardProjection(items []readmodel.ListedTodo, directions map[string]string) *assistantwire.TodoBoardProjection {
	items = slices.Clone(items)
	(withKnowledge(&Service{})).populateTodoEffectiveDirections(items, directions)
	facts := make([]projection.Facts, len(items))
	views := make([]assistantwire.TodoSummary, len(items))
	for i, item := range items {
		facts[i] = projection.Facts{ID: item.ID, PartOf: item.PartOf, Quiet: item.Quiet}
		if item.View != nil {
			views[i] = *item.View
		}
	}
	counts := projection.Counts(facts, views)
	return workspace.Project(readmodel.BoardRows(items), directions, true, false, &counts)
}

func requireBoardStatusGroup(t *testing.T, board *assistantwire.TodoBoardProjection, key assistantwire.TodoBoardSectionKey) assistantwire.TodoBoardStatusGroup {
	t.Helper()
	for _, group := range board.StatusGroups {
		if group.Key == key {
			return group
		}
	}
	t.Fatalf("board is missing %s", key)
	return assistantwire.TodoBoardStatusGroup{}
}

func TestTodosV2BoardProjectionSeparatesStatusFromAttention(t *testing.T) {
	at := time.Now()
	items := []readmodel.ListedTodo{
		{Todo: todobook.Todo{ID: "parent"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: todobook.Todo{ID: "step", PartOf: "parent"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: todobook.Todo{ID: "todo_od_independent", PartOf: "parent"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: todobook.Todo{ID: "quiet", Quiet: true}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: todobook.Todo{ID: "deferred"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, CanWait: true}},
		{Todo: todobook.Todo{ID: "plain", PartOf: "cancelled"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Section: assistantwire.TodoListSectionTodo}},
		{Todo: todobook.Todo{ID: "someday"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseSomeday, Section: assistantwire.TodoListSectionSomeday}},
		{Todo: todobook.Todo{ID: "cancelled", DoneAt: &at}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone, Reason: assistantwire.TodoReasonCanceled}},
		{Todo: todobook.Todo{ID: "fresh-cancellation", DoneAt: &at, CancelledAt: &at}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionJustFinished, Reason: assistantwire.TodoReasonClosedUnseen}},
		{Todo: todobook.Todo{ID: "done", DoneAt: &at}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone}},
		{Todo: todobook.Todo{ID: "review", Supervision: &todobook.Supervision{State: todobook.ReviewPending}}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking}},
		{Todo: todobook.Todo{ID: "working"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking}},
		{Todo: todobook.Todo{ID: "waiting"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting, Section: assistantwire.TodoListSectionWaiting}},
	}
	board := buildTodoBoardProjection(items, nil)
	wantCounts := assistantwire.TodoBoardCounts{NeedsYou: 2, CanWait: 1, InProgress: 1, PendingReview: 1, Waiting: 1, Todo: 1, Someday: 1, Done: 1, Cancelled: 2, OpenTotal: 8}
	if got := board.Counts; got != wantCounts {
		t.Errorf("board.counts = %+v, want %+v", got, wantCounts)
	}
	sections := map[wireids.TodoID]assistantwire.TodoBoardSectionKey{}
	for _, group := range board.StatusGroups {
		for _, entry := range group.Entries {
			sections[entry.TodoID] = group.Key
		}
	}
	for id, want := range map[wireids.TodoID]assistantwire.TodoBoardSectionKey{
		"step": "needs_you", "deferred": "can_wait", "plain": "todo",
		"cancelled": "cancelled", "fresh-cancellation": "cancelled", "done": "done", "someday": "someday",
		"review": "pending_review", "working": "in_progress", "waiting": "waiting",
	} {
		if got := sections[id]; got != want {
			t.Errorf("section of %s = %q, want %q", id, got, want)
		}
	}
}

func TestTodosV2BoardProjectionHTTPWithSavedOptOut(t *testing.T) {
	for _, quiet := range []bool{true, false} {
		s, _, _ := briefService(t, "Board projection HTTP test")
		setTodosV2Enabled(t, s, false)
		// todo_create takes only a direction_id that names a current direction (#25905).
		quietOn := quiet
		setSettings(t, s, func(v *Settings) { v.Leaders = append(v.Leaders, "dir_alpha"); v.TaskQuiet.Turn(quietOn) })

		// An empty list includes an empty board.
		emptyOff := doTodoHTTP(s, http.MethodGet, "/api/v1/todos", "")
		if emptyOff.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos (empty): %d %s", emptyOff.Code, emptyOff.Body.String())
		}
		var emptyOffMap map[string]json.RawMessage
		if err := json.Unmarshal(emptyOff.Body.Bytes(), &emptyOffMap); err != nil {
			t.Fatalf("decode empty list: %v", err)
		}
		if _, has := emptyOffMap["board"]; !has {
			t.Fatalf("empty list did not include the board: %s", emptyOff.Body)
		}

		// Create a goal with a folded child and a surfaced needs_you child.
		if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Goal Alpha", "direction_id": "dir_alpha"}); bad {
			t.Fatal(out)
		}
		goal, ok := todoByTitle(s, "Goal Alpha")
		if !ok {
			t.Fatal("missing Goal Alpha")
		}
		if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Child Quiet", "part_of": goal.ID}); bad {
			t.Fatal(out)
		}
		childQuiet, ok := todoByTitle(s, "Child Quiet")
		if !ok {
			t.Fatal("missing Child Quiet")
		}
		if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Child Blocked", "part_of": goal.ID}); bad {
			t.Fatal(out)
		}
		childBlocked, ok := todoByTitle(s, "Child Blocked")
		if !ok {
			t.Fatal("missing Child Blocked")
		}

		// Mark childBlocked with a failed start so it surfaces to Needs you.
		bookEditRow(s, childBlocked.ID, func(t *todobook.Todo) { t.StartError = "agent failed to launch" })

		onResp := doTodoHTTP(s, http.MethodGet, "/api/v1/todos", "")
		if onResp.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos on: %d %s", onResp.Code, onResp.Body.String())
		}
		var onPayload struct {
			Board  *assistantwire.TodoBoardProjection `json:"board"`
			Counts assistantwire.TodoCounts           `json:"counts"`
		}
		if err := json.Unmarshal(onResp.Body.Bytes(), &onPayload); err != nil {
			t.Fatalf("decode on payload: %v", err)
		}
		if onPayload.Board == nil {
			t.Fatal("expected non-nil board in GET /api/v1/todos")
		}
		b := onPayload.Board
		boardtest.AssertNeedsYouBoard(t, b, onPayload.Counts, quiet, wireids.TodoID(goal.ID), wireids.TodoID(childQuiet.ID), wireids.TodoID(childBlocked.ID))
		boardtest.AssertGoalBoardShape(t, b)
	}
}

func TestTodoProjectionExternalActivityGolden(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	created := now.Add(-time.Hour)
	row := readmodel.ListedTodo{Todo: todobook.Todo{ID: "todo_work", CreatedAt: created, UpdatedAt: created, Quiet: true,
		ExternalRun: &assistantwire.TodoExternalRun{Source: "workflow", RunID: "run-1", Status: assistantwire.TodoExternalRunStatusWaiting, UpdatedAt: now}}}
	facts := readmodel.Facts(row, nil, time.UTC)
	todoRevisionPrefsOf(Settings{TodosV2: new(false)}).Apply(&facts)
	for _, canonical := range []*assistantwire.TodoDisplayState{nil, {Section: "todo", Lifecycle: "open", ExecutionState: "idle"}} {
		facts.Canonical = canonical
		view := projection.View(facts, now)
		if view.Section != assistantwire.TodoListSectionNeedsYou || view.Reason != assistantwire.TodoReasonAgentAsks || !view.Since.Equal(now) || len(view.Asks) != 0 {
			t.Fatalf("external question with state %+v: %+v", canonical, view)
		}
		if got := projection.Counts([]projection.Facts{facts}, []assistantwire.TodoSummary{view}); got.Open != 1 || got.NeedsYou != 0 {
			t.Fatalf("quiet external question: %+v", got)
		}
		if got := todoTriageFromProjectionView(row, view, nil); !got.Last.Equal(now) || got.Rule != ruleAgentAsks {
			t.Fatalf("projected activity: %+v", got)
		}
	}
	if last := triageLastActivity(row, nil, time.Time{}, false); !last.Equal(created) {
		t.Fatalf("local activity included external run: %v", last)
	}
}

func TestTodoProjectionReviewVerdictGolden(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	accepted := now.Add(-time.Hour)
	ledger := &todobook.Supervision{State: todobook.ReviewAccepted, Reviews: []todobook.TaskReview{{At: accepted, Verdict: todobook.ReviewAccepted}}}
	row := todobook.Todo{ID: "todo_reopened", CreatedAt: accepted, UpdatedAt: now, ReopenedAt: &now, Supervision: ledger}
	if got := snapshotDoneRule(row, nil, nil, nil, now, time.UTC); got != ruleAccepted {
		t.Fatalf("reopened acceptance: %s", got)
	}
	ledger.Reviews = append(ledger.Reviews, todobook.TaskReview{At: now, Verdict: todobook.ReviewRework})
	if got := snapshotDoneRule(row, nil, nil, nil, now, time.UTC); got != ruleRest {
		t.Fatalf("newer rework verdict: %s", got)
	}
}
