package readmodel

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hub's one answer to where a to-do shows, for the cases its old copy of the SOP's rules was held to.

func sessionsOf(list ...proto.Session) map[[2]string]proto.Session {
	out := map[[2]string]proto.Session{}
	for _, c := range list {
		out[[2]string{c.MachineID, c.SessionID}] = c
	}
	return out
}

func viewAt(row ListedTodo, now time.Time, sessions ...proto.Session) assistantwire.TodoSummary {
	return projection.View(Facts(row, sessionsOf(sessions...), time.UTC), now)
}

type place struct {
	section assistantwire.TodoListSection
	reason  assistantwire.TodoReason
}

func placeOf(v assistantwire.TodoSummary) place { return place{v.Section, v.Reason} }

// sharedCases are the to-dos of a file of the clients' shared cases (spec/fixtures/triage).
type sharedCase struct {
	Name  string `json:"name"`
	Input struct {
		Now          time.Time       `json:"now"`
		Sessions     []proto.Session `json:"sessions"`
		Todo         ListedTodo      `json:"todo"`
		Todos        []ListedTodo    `json:"todos"`
		IncludeQuiet bool            `json:"include_quiet"`
	} `json:"input"`
	Expected struct {
		Open      int      `json:"open"`
		Cancelled int      `json:"cancelled"`
		Keys      []string `json:"keys"`
	} `json:"expected"`
}

func sharedCases(t *testing.T, file string) []sharedCase {
	t.Helper()
	raw, err := os.ReadFile("../../../../../spec/fixtures/triage/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []sharedCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || len(f.Cases) == 0 {
		t.Fatalf("%s: %v (%d cases)", file, err, len(f.Cases))
	}
	return f.Cases
}

func TestRelatedKeysFollowTheSharedCases(t *testing.T) {
	for _, c := range sharedCases(t, "related.json") {
		t.Run(c.Name, func(t *testing.T) {
			if got := projection.RelatedKeys(Facts(c.Input.Todo, nil, nil)); !slices.Equal(got, c.Expected.Keys) {
				t.Fatalf("got %v, want %v", got, c.Expected.Keys)
			}
		})
	}
}

// The header's numbers over the shared lists. The view has no rows of related to-dos: each to-do counts alone.
func TestCountsFollowTheSharedLists(t *testing.T) {
	// To the view an inactive to-do, and an accepted one nobody closed, is open work; the SOP shelves and finishes them.
	inactiveIsOpen := map[string]int{"merges_related": 5, "counts_open_shelved_finished": 3, "concern_stale_next_to_task": 2}
	for _, c := range sharedCases(t, "groups.json") {
		t.Run(c.Name, func(t *testing.T) {
			list := c.Input.Todos
			if !c.Input.IncludeQuiet {
				list = slices.DeleteFunc(list, func(t ListedTodo) bool { return t.Quiet })
			}
			facts, cancelled := make([]projection.Facts, len(list)), 0
			for i, row := range list {
				facts[i] = Facts(row, sessionsOf(c.Input.Sessions...), time.UTC)
				if row.Cancelled() {
					cancelled++
				}
			}
			want, redesigned := inactiveIsOpen[c.Name]
			if !redesigned {
				want = c.Expected.Open
			}
			if open := projection.Counts(facts, projection.Views(facts, c.Input.Now)).Open; open != want || cancelled != c.Expected.Cancelled {
				t.Errorf("open %d, want %d; cancelled %d, want %d", open, want, cancelled, c.Expected.Cancelled)
			}
		})
	}
}

func TestAPermanentErrorWithStaleTransientWorkIsInterrupted(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	td := todobook.Todo{ID: "t", CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Agents: []todobook.TodoAgent{
		{MachineID: "m", SessionID: "replacement", LinkedAt: now.Add(-time.Minute)}, {MachineID: "m", SessionID: "old", LinkedAt: now.Add(-time.Hour)},
	}}
	old := proto.Session{MachineID: "m", SessionID: "old", State: proto.StateIdle, StateSince: now.Add(-30 * time.Minute), Status: proto.StatusDone,
		TurnError: "Context unavailable", TurnErrorKind: proto.TurnErrorUnrecoverable,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient}}
	only := td
	only.Agents = td.Agents[1:]
	if got := viewAt(ListedTodo{Todo: only}, now, old); got.Reason != assistantwire.TodoReasonInterrupted {
		t.Fatalf("permanent error with stale transient work: got %+v, want interrupted", placeOf(got))
	}
	working := proto.Session{MachineID: "m", SessionID: "replacement", State: proto.StateWorking, Status: proto.StatusWorking, StateSince: now.Add(-time.Minute)}
	if got := viewAt(ListedTodo{Todo: td}, now, old, working); got.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("a newer run at work: got %+v, want working", placeOf(got))
	}
	retrying := proto.Session{MachineID: "m", SessionID: "replacement", State: proto.StateIdle, Status: proto.StatusIdle, StateSince: now.Add(-time.Minute),
		TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, WakeAt: now.Add(time.Minute)}}
	if got := viewAt(ListedTodo{Todo: td}, now, old, retrying); got.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("a newer run the hub retries: got %+v, want working", placeOf(got))
	}
}

// Dismissed agents are not the apps': one still asking does not make the to-do wait.
func TestADismissedAgentsQuestionDoesNotHoldTheTodo(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	gone := now.Add(-time.Hour)
	td := ListedTodo{Todo: todobook.Todo{ID: "t", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour), Origin: "c",
		Agents: []todobook.TodoAgent{{MachineID: "m", SessionID: "ask", DismissedAt: &gone}}}}
	if got := viewAt(td, now, proto.Session{MachineID: "m", SessionID: "ask", State: proto.StateNeedsYou, UpdatedAt: now}); got.Reason != assistantwire.TodoReasonRest {
		t.Fatalf("got %+v", placeOf(got))
	}
}

// A parked to-do shows what its run does, and what asks the owner, before its park.
func TestAParkedTodosRunAndAsksComeFirst(t *testing.T) {
	now := time.Now()
	todo := ListedTodo{Todo: todobook.Todo{ID: "example", Stage: "review",
		Agents:      []todobook.TodoAgent{{MachineID: "box", SessionID: "worker"}},
		Supervision: &todobook.Supervision{State: todobook.ReviewParked, Parked: &todobook.Parked{Reason: "The release waits for its window", Until: now.Add(time.Hour), WaitingOn: todobook.ParkExternalEvent}}}}
	session := proto.Session{MachineID: "box", SessionID: "worker", State: proto.StateIdle,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal}}
	check := func(section assistantwire.TodoListSection, reason assistantwire.TodoReason) {
		t.Helper()
		if got := placeOf(viewAt(todo, now, session)); got != (place{section, reason}) {
			t.Fatalf("got %+v, want %s/%s", got, section, reason)
		}
	}
	check(assistantwire.TodoListSectionWorking, assistantwire.TodoReasonBackground) // the run itself waits outside
	wait := session.Work
	session.Work = nil
	check(assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonParked)
	session.Work = wait
	session.Background = []proto.BackgroundTask{{Kind: "command"}}
	check(assistantwire.TodoListSectionWorking, assistantwire.TodoReasonBackground)
	session.Background = nil
	session.Hierarchy = &proto.SessionHierarchy{Children: &proto.SessionChildren{Total: 1, Working: 1}}
	check(assistantwire.TodoListSectionWorking, assistantwire.TodoReasonBackground)
	session.Hierarchy = nil
	session.Work.Phase = proto.WorkWorking
	check(assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning)
	session.Work.Phase = proto.WorkBlocked
	todo.Ask = &TodoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{Outcome: acceptance.OutcomeDecide, Verdict: "Choose a release track", AskedAt: now}}
	check(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides)
	todo.Ask = nil
	session.State = proto.StateNeedsYou
	check(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonAgentAsks)
}

func TestWaitingForMergeUsesFreshMatchingPRFacts(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	url := "https://example.com/repo/pull/42"
	withFacts := func() ListedTodo {
		return ListedTodo{Todo: todobook.Todo{ID: "pr", Title: "PR task", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute), Origin: "main", PRURL: url,
			PRStatus: &stages.TodoPRStatus{URL: url, State: "open", Review: "approved", Checks: "success", CheckedAt: now}}}
	}
	assertNotPR := func(name string, td ListedTodo, sessions ...proto.Session) {
		t.Helper()
		if got := viewAt(td, now, sessions...); got.Reason == assistantwire.TodoReasonPrOpen {
			t.Errorf("%s incorrectly waits for merge: %+v", name, placeOf(got))
		}
	}

	// Current observations outweigh stage hints while the task is still open.
	open := withFacts()
	open.Stage = "deploy"
	if got := placeOf(viewAt(open, now)); got != (place{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}) {
		t.Fatalf("fresh open PR facts lost to the stage: %+v", got)
	}
	// An unaccepted live delivery still awaits review, and accepted work stays finished, whatever their PR facts say.
	live := withFacts()
	live.Delivery = &stages.TodoDelivery{State: stages.DeliveryLive, At: now}
	accepted := withFacts()
	accepted.Supervision = &todobook.Supervision{Supervisor: "main", State: todobook.ReviewAccepted, Reviews: []todobook.TaskReview{{At: now.Add(-time.Minute), Verdict: todobook.ReviewAccepted}}}
	for name, td := range map[string]ListedTodo{"deployed": live, "accepted": accepted} {
		got := viewAt(td, now)
		if placeOf(got) != (place{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen}) || !got.Line.HasKey(assistantwire.TodoLineKey(name)) || !workspace.ViewCountsAsOpen(got) {
			t.Errorf("%s task with a fresh open PR: %+v, line %+v", name, placeOf(got), got.Line)
		}
	}

	stale := withFacts()
	stale.PRStatus.CheckedAt = now.Add(-16 * time.Minute)
	stale.Delivery = &stages.TodoDelivery{State: stages.DeliveryPR}
	assertNotPR("stale", stale)
	mismatch := withFacts()
	mismatch.PRStatus.URL = "https://example.com/repo/pull/43"
	assertNotPR("mismatched URL", mismatch)
	draft := withFacts()
	draft.PRStatus.Draft = true
	assertNotPR("draft", draft)
	for _, state := range []string{"merged", "closed"} {
		terminal := withFacts()
		terminal.PRStatus.State = state
		terminal.Delivery = &stages.TodoDelivery{State: stages.DeliveryPR}
		assertNotPR(state, terminal)
	}
	completed := withFacts()
	doneAt := now.Add(-time.Minute)
	completed.DoneAt = &doneAt
	assertNotPR("completed todo", completed)
	for _, state := range []string{proto.StateWorking, proto.StateNeedsYou} {
		active := withFacts()
		active.Agents = []todobook.TodoAgent{{MachineID: "m", SessionID: state}}
		assertNotPR("active "+state, active, proto.Session{MachineID: "m", SessionID: state, State: state, Status: proto.StatusWorking, UpdatedAt: now})
	}
	decision := withFacts()
	decision.Supervision = &todobook.Supervision{State: todobook.ReviewNeedsUser}
	assertNotPR("owner review", decision)
	decision = withFacts()
	decision.Ask = &TodoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{Outcome: acceptance.OutcomeDecide, Verdict: "Choose a release track", AskedAt: now}}
	assertNotPR("owner ask", decision)
}

// An open concern stays open work (#3582): an accepted review or a live delivery does not finish it, a failed start
// does not ask for a retry days later, and while an agent of it runs it is in Working. Closed by its report, it is
// done like any other.
func TestAnOpenConcernIsNotFinished(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	old, just := now.Add(-5*24*time.Hour), now.Add(-time.Minute)
	running := proto.Session{MachineID: "m", SessionID: "s", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now}
	for _, tc := range []struct {
		name string
		edit func(*todobook.Todo)
		want place
	}{
		{"quiet", func(*todobook.Todo) {}, place{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"running", func(t *todobook.Todo) { t.Agents = []todobook.TodoAgent{{MachineID: "m", SessionID: "s"}} }, place{assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning}},
		{"failed start", func(t *todobook.Todo) { t.StartError = "no launcher" }, place{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"accepted", func(t *todobook.Todo) {
			t.Supervision = &todobook.Supervision{State: todobook.ReviewAccepted, Reviews: []todobook.TaskReview{{Verdict: todobook.ReviewAccepted, At: old}}}
		}, place{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"deployed", func(t *todobook.Todo) { t.Delivery = &stages.TodoDelivery{State: stages.DeliveryLive, At: old} }, place{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"reported", func(t *todobook.Todo) { t.DoneAt = &just }, place{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen}},
	} {
		concern := todobook.Todo{ID: "c", Kind: db.KindConcern, Origin: "main", CreatedAt: old, UpdatedAt: old}
		tc.edit(&concern)
		if got := placeOf(viewAt(ListedTodo{Todo: concern}, now, running)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// Only the Inactive mark tells a quiet task from a quiet concern of the same age.
	task := todobook.Todo{ID: "t", Origin: "main", CreatedAt: old, UpdatedAt: old}
	concern := task
	concern.Kind = db.KindConcern
	if viewAt(ListedTodo{Todo: task}, now).Inactive.IsZero() || !viewAt(ListedTodo{Todo: concern}, now).Inactive.IsZero() {
		t.Error("a quiet task is inactive, a quiet concern never is")
	}
}

func TestPRFactsCannotReopenCompletedTasks(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	const pr = "https://github.com/nwverse/persona/pull/123"
	for _, tc := range []struct {
		name, review, delivery, kind string
		closed                       bool
		want                         place
		open                         bool
	}{
		{"accepted", todobook.ReviewAccepted, stages.DeliveryPR, "", false, place{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen}, true},
		{"deployed", "", stages.DeliveryLive, "", false, place{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen}, true},
		{"closed", "", stages.DeliveryPR, "", true, place{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen}, false},
		{"unfinished PR", "", stages.DeliveryPR, "", false, place{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}, true},
		{"accepted concern", todobook.ReviewAccepted, stages.DeliveryPR, db.KindConcern, false, place{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}, true},
		{"deployed concern", "", stages.DeliveryLive, db.KindConcern, false, place{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			td := todobook.Todo{ID: "pr-task", Kind: tc.kind, Origin: "main", CreatedAt: old, UpdatedAt: old,
				PRURL: pr, Stage: "review",
				PRStatus: &stages.TodoPRStatus{URL: pr, State: "open", CheckedAt: now},
				Delivery: &stages.TodoDelivery{State: tc.delivery, At: old}}
			if tc.review != "" {
				td.Supervision = &todobook.Supervision{State: tc.review, Reviews: []todobook.TaskReview{{Verdict: tc.review, At: old}}}
			}
			if tc.closed {
				td.DoneAt = &old
			}
			facts := []projection.Facts{Facts(ListedTodo{Todo: td}, nil, time.UTC)}
			views := projection.Views(facts, now)
			if got := placeOf(views[0]); got != tc.want || (projection.Counts(facts, views).Open == 1) != tc.open {
				t.Fatalf("fresh open PR facts changed completion: %+v, open=%v; want %+v open=%v", got, projection.Counts(facts, views).Open, tc.want, tc.open)
			}
		})
	}
}

func TestADeferredTurnErrorIsNoInterruption(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	td := ListedTodo{Todo: todobook.Todo{ID: "t-deferred", CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Origin: "main",
		Agents: []todobook.TodoAgent{{MachineID: "m4", SessionID: "s1"}}}}
	for _, deferred := range []bool{false, true} {
		got := viewAt(td, now, proto.Session{MachineID: "m4", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusDone,
			TurnError:     "There's an issue with the selected model (provider/missing-model).",
			TurnErrorCode: proto.TurnErrorModelRoute, Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Deferred: deferred}})
		if (got.Reason == assistantwire.TodoReasonInterrupted) == deferred {
			t.Fatalf("deferred %v reads as %+v", deferred, placeOf(got))
		}
	}
}
