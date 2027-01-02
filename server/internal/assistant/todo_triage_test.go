//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"maps"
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

// The clients' SOP cases (spec/fixtures/triage, web/src/lib/todo-triage-fixture.test.ts reads the same file): the hub's
// readers place every to-do in the same section by the same rule, but where the redesign decides otherwise. The view
// behind it is held below.

type triageFixtureCase struct {
	Name  string `json:"name"`
	Input struct {
		Now        time.Time       `json:"now"`
		Sessions   []proto.Session `json:"sessions"`
		Todo       listedTodo      `json:"todo"`
		RestoredAt time.Time       `json:"restored_at"`
	} `json:"input"`
	Expected struct {
		Section string    `json:"section"`
		Rule    string    `json:"rule"`
		Last    time.Time `json:"last"`
	} `json:"expected"`
}

func readTriageCases(t *testing.T) []triageFixtureCase {
	t.Helper()
	b, err := os.ReadFile("../../../spec/fixtures/triage/triage.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Version int                 `json:"version"`
		Cases   []triageFixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Version != 1 || len(f.Cases) == 0 {
		t.Fatalf("%v (version %d, %d cases)", err, f.Version, len(f.Cases))
	}
	return f.Cases
}

// redesignedPlaces are the shared cases the redesign decides otherwise, as section and rule
// (docs/assistant/todo-status-sop.md "The hub's view").
var redesignedPlaces = map[string][2]string{
	"closed_recently":                            {"just_done", "closed"},          // SOP: done, closed
	"accepted_reopened":                          {"just_done", "accepted"},        // SOP: done, accepted
	"failed_start_old":                           {"shelved", "stale"},             // SOP: done, failed_start
	"usage_limit_waits":                          {"working", "agent_running"},     // SOP: other, rest
	"cancelled_precedes_agent_and_closed_states": {"just_done", "closed"},          // SOP: cancelled, cancelled
	"closed_seen_before_close":                   {"just_done", "closed"},          // SOP: done, closed
	"accepted_seen":                              {"just_done", "accepted"},        // SOP: done, accepted
	"finished_unseen_seen":                       {"just_done", "finished_unseen"}, // SOP: check, seen
	"finished_unseen_seen_then_inactive":         {"check", "seen"},                // SOP: shelved, stale
	"finished_unseen_seen_pr_open":               {"just_done", "finished_unseen"}, // SOP: pr, pr_open
	"parked_unread_pr_open":                      {"working", "agent_running"},     // SOP: pr, pr_open
	"pending_review_unseen_pr_open":              {"working", "agent_running"},     // SOP: just_done, finished_unseen
	"pending_review_seen_pr_open":                {"working", "agent_running"},     // SOP: just_done, finished_unseen
	"accepted_pr_open":                           {"just_done", "accepted"},        // SOP: done, accepted
	"accepted_seen_pr_open":                      {"just_done", "accepted"},        // SOP: done, accepted
	"concern_failed_start_old":                   {"shelved", "stale"},             // SOP: other, rest
	"concern_closed_failed_start_old":            {"shelved", "stale"},             // SOP: done, failed_start
	"concern_finished_seen":                      {"just_done", "finished_unseen"}, // SOP: other, rest
	"personal_verification_open_before_ask":      {"check", "seen"},                // SOP: waiting, owner_decides
	"personal_verification_open_with_ask":        {"check", "seen"},                // SOP: waiting, owner_decides
}

func TestTriageFollowsTheSharedCases(t *testing.T) {
	left := maps.Clone(redesignedPlaces)
	for _, c := range readTriageCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			td := c.Input.Todo
			if at := c.Input.RestoredAt; !at.IsZero() {
				td.RestoredAt = &at
			}
			want := [2]string{c.Expected.Section, c.Expected.Rule}
			if redesigned, ok := left[c.Name]; ok {
				if delete(left, c.Name); redesigned == want {
					t.Fatal("the shared case says so too: drop it from redesignedPlaces")
				}
				want = redesigned
			}
			got := placeForTest(td, lookupOf(c.Input.Sessions), c.Input.Now)
			if got.Section != want[0] || got.Rule != want[1] {
				t.Fatalf("got %s / %s, want %s / %s", got.Section, got.Rule, want[0], want[1])
			}
			if !c.Expected.Last.IsZero() && !got.Last.Equal(c.Expected.Last) {
				t.Fatalf("last %v, want %v", got.Last, c.Expected.Last)
			}
		})
	}
	if len(left) != 0 {
		t.Fatalf("no shared case is named %v", slices.Collect(maps.Keys(left)))
	}
}

func TestTodoBookSupersededActiveReplacementAndPlanIsolation(t *testing.T) {
	s, _ := newQuietService(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	failedAt, cancelAt := now.Add(-2*time.Hour), now.Add(-time.Hour)
	failedLogin := &todobook.Todo{ID: "todo_fail_login", Title: "Fix login crash #512", PlanID: "plan_batch", CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline"}
	failedDocs := &todobook.Todo{ID: "todo_fail_docs", Title: "Update account guide", PlanID: "plan_batch", CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline"}
	activeLogin := &todobook.Todo{ID: "todo_active_login", Title: "Fix login crash #512", PlanID: "plan_batch", CreatedAt: cancelAt, UpdatedAt: now.Add(-10 * time.Minute)}
	cancelledDocs := &todobook.Todo{ID: "todo_cancel_docs", Title: "Update account guide", PlanID: "plan_batch", CreatedAt: cancelAt, UpdatedAt: cancelAt, DoneAt: &cancelAt, CancelledAt: &cancelAt, DoneBy: db.DoneByCancelled}
	openConcernDocs := &todobook.Todo{ID: "todo_concern_docs", Title: "Update account guide", Kind: db.KindConcern, CreatedAt: cancelAt, UpdatedAt: now.Add(-30 * time.Minute)}
	failedClosedPlan := &todobook.Todo{ID: "todo_fail_closed_plan", Title: "Deploy billing service", PlanID: "plan_done", CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "no launcher"}
	doneClosedPlan := &todobook.Todo{ID: "todo_done_closed_plan", Title: "Verify billing rollout", PlanID: "plan_done", CreatedAt: failedAt, UpdatedAt: cancelAt, DoneAt: &cancelAt, DoneBy: db.DoneByReview}

	somedayUntil := now.Add(24 * time.Hour)
	somedayDocs := &todobook.Todo{
		ID: "todo_someday_docs", Title: "Update docs", SomedayUntil: &somedayUntil,
		CreatedAt: now.Add(-20 * time.Minute), UpdatedAt: now,
	}
	all := []*todobook.Todo{failedLogin, failedDocs, activeLogin, cancelledDocs, openConcernDocs, somedayDocs, failedClosedPlan, doneClosedPlan}
	seed := map[string]*todobook.Todo{}
	for _, td := range all {
		seed[td.ID] = td
	}
	seedTodoMap(s, seed)

	rows := make([]listedTodo, len(all))
	for i, td := range all {
		rows[i] = listedTodo{Todo: *td}
	}
	gotBook := s.todoSupersededFor(rows, now)
	if target, ok := gotBook[failedLogin.ID]; !ok || target[0] != activeLogin.ID || target[1] != activeLogin.Title {
		t.Fatalf("todoSupersededFor[failedLogin] = %v (%v), want %s", target, ok, activeLogin.ID)
	}
	if target, ok := gotBook[failedDocs.ID]; ok {
		t.Fatalf("todoSupersededFor[failedDocs] = %v, want unsuperseded", target)
	}
	if target, ok := gotBook[failedClosedPlan.ID]; !ok || target[0] != doneClosedPlan.ID {
		t.Fatalf("todoSupersededFor[failedClosedPlan] = %v (%v), want %s", target, ok, doneClosedPlan.ID)
	}
	facts := make([]projection.Facts, len(rows))
	for i := range rows {
		facts[i] = supersededFacts(rows[i].Todo)
	}
	if whole := projection.SupersededWithSessionsAt(facts, now); !whole[failedLogin.ID] || whole[failedDocs.ID] || !whole[failedClosedPlan.ID] {
		t.Fatalf("over the whole list: %v", whole)
	}
	bookEditRow(s, activeLogin.ID, func(t *todobook.Todo) { t.Title = "Completely unrelated follow-up" })
	if target, ok := s.todoSupersededFor([]listedTodo{{Todo: *failedLogin}}, now)[failedLogin.ID]; ok {
		t.Fatalf("after retitling activeLogin, failedLogin should no longer be superseded; got %v", target)
	}
}

// The hub's one answer to where a to-do shows, for the cases its old copy of the SOP's rules was held to.

func sessionsByRun(list ...proto.Session) map[[2]string]proto.Session {
	out := map[[2]string]proto.Session{}
	for _, c := range list {
		out[[2]string{c.MachineID, c.SessionID}] = c
	}
	return out
}

func todoViewAt(row listedTodo, now time.Time, sessions ...proto.Session) assistantwire.TodoSummary {
	return projection.View(projectionFacts(row, sessionsByRun(sessions...), time.UTC), now)
}

type listPlace struct {
	section assistantwire.TodoListSection
	reason  assistantwire.TodoReason
}

func listPlaceOf(v assistantwire.TodoSummary) listPlace { return listPlace{v.Section, v.Reason} }

// sharedTriageCases are the to-dos of a file of the clients' shared cases (spec/fixtures/triage).
type sharedTriageCase struct {
	Name  string `json:"name"`
	Input struct {
		Now          time.Time       `json:"now"`
		Sessions     []proto.Session `json:"sessions"`
		Todo         listedTodo      `json:"todo"`
		Todos        []listedTodo    `json:"todos"`
		IncludeQuiet bool            `json:"include_quiet"`
	} `json:"input"`
	Expected struct {
		Open      int      `json:"open"`
		Cancelled int      `json:"cancelled"`
		Keys      []string `json:"keys"`
	} `json:"expected"`
}

func sharedTriageCases(t *testing.T, file string) []sharedTriageCase {
	t.Helper()
	raw, err := os.ReadFile("../../../spec/fixtures/triage/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []sharedTriageCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || len(f.Cases) == 0 {
		t.Fatalf("%s: %v (%d cases)", file, err, len(f.Cases))
	}
	return f.Cases
}

func TestTriageRelatedKeysFollowTheSharedCases(t *testing.T) {
	for _, c := range sharedTriageCases(t, "related.json") {
		t.Run(c.Name, func(t *testing.T) {
			if got := projection.RelatedKeys(projectionFacts(c.Input.Todo, nil, nil)); !slices.Equal(got, c.Expected.Keys) {
				t.Fatalf("got %v, want %v", got, c.Expected.Keys)
			}
		})
	}
}

// The header's numbers over the shared lists. The view has no rows of related to-dos: each to-do counts alone.
func TestTriageTodosFollowsTheSharedCases(t *testing.T) {
	// To the view an inactive to-do, and an accepted one nobody closed, is open work; the SOP shelves and finishes them.
	inactiveIsOpen := map[string]int{"merges_related": 5, "counts_open_shelved_finished": 3, "concern_stale_next_to_task": 2}
	for _, c := range sharedTriageCases(t, "groups.json") {
		t.Run(c.Name, func(t *testing.T) {
			list := c.Input.Todos
			if !c.Input.IncludeQuiet {
				list = slices.DeleteFunc(list, func(t listedTodo) bool { return t.Quiet })
			}
			facts, cancelled := make([]projection.Facts, len(list)), 0
			for i, row := range list {
				facts[i] = projectionFacts(row, sessionsByRun(c.Input.Sessions...), time.UTC)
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

func TestTriageDueByUsesUTCWithoutAUserZone(t *testing.T) {
	row, user := listedTodo{Todo: todobook.Todo{ID: "due", DueDate: "2026-11-10"}}, time.FixedZone("user", 8*60*60)
	for _, tc := range []struct {
		zone, in *time.Location
		want     string
	}{{nil, time.UTC, "2026-11-11T00:00:00Z"}, {user, user, "2026-11-11T00:00:00+08:00"}} {
		f := projectionFacts(row, nil, tc.zone)
		if at, _, allDay, ok := projection.DueMoments(&f); !ok || !allDay || at.Location() != tc.in || at.Format(time.RFC3339) != tc.want {
			t.Fatalf("zone %v: due %v (%v), all day %v, %v", tc.zone, at, at.Location(), allDay, ok)
		}
	}
}

func TestTriageTransientReplacementWithTurnErrorOutranksOldInterruption(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	td := todobook.Todo{ID: "t", CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Agents: []todobook.TodoAgent{
		{MachineID: "m", SessionID: "replacement", LinkedAt: now.Add(-time.Minute)}, {MachineID: "m", SessionID: "old", LinkedAt: now.Add(-time.Hour)},
	}}
	old := proto.Session{MachineID: "m", SessionID: "old", State: proto.StateIdle, StateSince: now.Add(-30 * time.Minute), Status: proto.StatusDone,
		TurnError: "Context unavailable", TurnErrorKind: proto.TurnErrorUnrecoverable,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient}}
	only := td
	only.Agents = td.Agents[1:]
	if got := todoViewAt(listedTodo{Todo: only}, now, old); got.Reason != assistantwire.TodoReasonInterrupted {
		t.Fatalf("permanent error with stale transient work: got %+v, want interrupted", listPlaceOf(got))
	}
	working := proto.Session{MachineID: "m", SessionID: "replacement", State: proto.StateWorking, Status: proto.StatusWorking, StateSince: now.Add(-time.Minute)}
	if got := todoViewAt(listedTodo{Todo: td}, now, old, working); got.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("a newer run at work: got %+v, want working", listPlaceOf(got))
	}
	retrying := proto.Session{MachineID: "m", SessionID: "replacement", State: proto.StateIdle, Status: proto.StatusIdle, StateSince: now.Add(-time.Minute),
		TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, WakeAt: now.Add(time.Minute)}}
	if got := todoViewAt(listedTodo{Todo: td}, now, old, retrying); got.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("a newer run the hub retries: got %+v, want working", listPlaceOf(got))
	}
}

// Dismissed agents are not the apps': one still asking does not make the to-do wait.
func TestTriageLeavesDismissedAgentsOut(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	gone := now.Add(-time.Hour)
	td := listedTodo{Todo: todobook.Todo{ID: "t", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour), Origin: "c",
		Agents: []todobook.TodoAgent{{MachineID: "m", SessionID: "ask", DismissedAt: &gone}}}}
	if got := todoViewAt(td, now, proto.Session{MachineID: "m", SessionID: "ask", State: proto.StateNeedsYou, UpdatedAt: now}); got.Reason != assistantwire.TodoReasonRest {
		t.Fatalf("got %+v", listPlaceOf(got))
	}
}

// A parked to-do shows what its run does, and what asks the owner, before its park.
func TestExplicitParkOutranksStoppedExternalWait(t *testing.T) {
	now := time.Now()
	todo := listedTodo{Todo: todobook.Todo{ID: "example", Stage: "review",
		Agents:      []todobook.TodoAgent{{MachineID: "box", SessionID: "worker"}},
		Supervision: &todobook.Supervision{State: todobook.ReviewParked, Parked: &todobook.Parked{Reason: "The release waits for its window", Until: now.Add(time.Hour), WaitingOn: todobook.ParkExternalEvent}}}}
	session := proto.Session{MachineID: "box", SessionID: "worker", State: proto.StateIdle,
		Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal}}
	check := func(section assistantwire.TodoListSection, reason assistantwire.TodoReason) {
		t.Helper()
		if got := listPlaceOf(todoViewAt(todo, now, session)); got != (listPlace{section, reason}) {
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
	todo.Ask = &todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{Outcome: acceptance.OutcomeDecide, Verdict: "Choose a release track", AskedAt: now}}
	check(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides)
	todo.Ask = nil
	session.State = proto.StateNeedsYou
	check(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonAgentAsks)
}

func TestTriageWaitingForMergeUsesFreshMatchingPRFacts(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	url := "https://example.com/repo/pull/42"
	withFacts := func() listedTodo {
		return listedTodo{Todo: todobook.Todo{ID: "pr", Title: "PR task", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute), Origin: "main", PRURL: url,
			PRStatus: &stages.TodoPRStatus{URL: url, State: "open", Review: "approved", Checks: "success", CheckedAt: now}}}
	}
	assertNotPR := func(name string, td listedTodo, sessions ...proto.Session) {
		t.Helper()
		if got := todoViewAt(td, now, sessions...); got.Reason == assistantwire.TodoReasonPrOpen {
			t.Errorf("%s incorrectly waits for merge: %+v", name, listPlaceOf(got))
		}
	}

	// Current observations outweigh stage hints while the task is still open.
	open := withFacts()
	open.Stage = "deploy"
	if got := listPlaceOf(todoViewAt(open, now)); got != (listPlace{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}) {
		t.Fatalf("fresh open PR facts lost to the stage: %+v", got)
	}
	// An unaccepted live delivery still awaits review, and accepted work stays finished, whatever their PR facts say.
	live := withFacts()
	live.Delivery = &stages.TodoDelivery{State: stages.DeliveryLive, At: now}
	accepted := withFacts()
	accepted.Supervision = &todobook.Supervision{Supervisor: "main", State: todobook.ReviewAccepted, Reviews: []todobook.TaskReview{{At: now.Add(-time.Minute), Verdict: todobook.ReviewAccepted}}}
	for name, td := range map[string]listedTodo{"deployed": live, "accepted": accepted} {
		got := todoViewAt(td, now)
		if listPlaceOf(got) != (listPlace{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen}) || !got.Line.HasKey(assistantwire.TodoLineKey(name)) || !workspace.ViewCountsAsOpen(got) {
			t.Errorf("%s task with a fresh open PR: %+v, line %+v", name, listPlaceOf(got), got.Line)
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
	decision.Ask = &todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{Outcome: acceptance.OutcomeDecide, Verdict: "Choose a release track", AskedAt: now}}
	assertNotPR("owner ask", decision)
}

// An open concern stays open work (#3582): an accepted review or a live delivery does not finish it, a failed start
// does not ask for a retry days later, and while an agent of it runs it is in Working. Closed by its report, it is
// done like any other.
func TestTriageNeverShelvesAConcern(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	old, just := now.Add(-5*24*time.Hour), now.Add(-time.Minute)
	running := proto.Session{MachineID: "m", SessionID: "s", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now}
	for _, tc := range []struct {
		name string
		edit func(*todobook.Todo)
		want listPlace
	}{
		{"quiet", func(*todobook.Todo) {}, listPlace{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"running", func(t *todobook.Todo) { t.Agents = []todobook.TodoAgent{{MachineID: "m", SessionID: "s"}} }, listPlace{assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning}},
		{"failed start", func(t *todobook.Todo) { t.StartError = "no launcher" }, listPlace{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"accepted", func(t *todobook.Todo) {
			t.Supervision = &todobook.Supervision{State: todobook.ReviewAccepted, Reviews: []todobook.TaskReview{{Verdict: todobook.ReviewAccepted, At: old}}}
		}, listPlace{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"deployed", func(t *todobook.Todo) { t.Delivery = &stages.TodoDelivery{State: stages.DeliveryLive, At: old} }, listPlace{assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest}},
		{"reported", func(t *todobook.Todo) { t.DoneAt = &just }, listPlace{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen}},
	} {
		concern := todobook.Todo{ID: "c", Kind: db.KindConcern, Origin: "main", CreatedAt: old, UpdatedAt: old}
		tc.edit(&concern)
		if got := listPlaceOf(todoViewAt(listedTodo{Todo: concern}, now, running)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// Only the Inactive mark tells a quiet task from a quiet concern of the same age.
	task := todobook.Todo{ID: "t", Origin: "main", CreatedAt: old, UpdatedAt: old}
	concern := task
	concern.Kind = db.KindConcern
	if todoViewAt(listedTodo{Todo: task}, now).Inactive.IsZero() || !todoViewAt(listedTodo{Todo: concern}, now).Inactive.IsZero() {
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
		want                         listPlace
		open                         bool
	}{
		{"accepted", todobook.ReviewAccepted, stages.DeliveryPR, "", false, listPlace{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen}, true},
		{"deployed", "", stages.DeliveryLive, "", false, listPlace{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen}, true},
		{"closed", "", stages.DeliveryPR, "", true, listPlace{assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen}, false},
		{"unfinished PR", "", stages.DeliveryPR, "", false, listPlace{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}, true},
		{"accepted concern", todobook.ReviewAccepted, stages.DeliveryPR, db.KindConcern, false, listPlace{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}, true},
		{"deployed concern", "", stages.DeliveryLive, db.KindConcern, false, listPlace{assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonPrOpen}, true},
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
			facts := []projection.Facts{projectionFacts(listedTodo{Todo: td}, nil, time.UTC)}
			views := projection.Views(facts, now)
			if got := listPlaceOf(views[0]); got != tc.want || (projection.Counts(facts, views).Open == 1) != tc.open {
				t.Fatalf("fresh open PR facts changed completion: %+v, open=%v; want %+v open=%v", got, projection.Counts(facts, views).Open, tc.want, tc.open)
			}
		})
	}
}

func TestTriageDeferredWorkCardNotInterrupted(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	td := listedTodo{Todo: todobook.Todo{ID: "t-deferred", CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Origin: "main",
		Agents: []todobook.TodoAgent{{MachineID: "m4", SessionID: "s1"}}}}
	for _, deferred := range []bool{false, true} {
		got := todoViewAt(td, now, proto.Session{MachineID: "m4", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusDone,
			TurnError:     "There's an issue with the selected model (provider/missing-model).",
			TurnErrorCode: proto.TurnErrorModelRoute, Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Deferred: deferred}})
		if (got.Reason == assistantwire.TodoReasonInterrupted) == deferred {
			t.Fatalf("deferred %v reads as %+v", deferred, listPlaceOf(got))
		}
	}
}
