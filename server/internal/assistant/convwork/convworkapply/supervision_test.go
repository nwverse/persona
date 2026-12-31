package convworkapply_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestSupervisedConversationTurn(t *testing.T) {
	now := time.Now()
	var cache convworkapply.Cache
	run := channel.Run{Channel: "example", ReplyTo: "request", MachineID: "host", SessionID: "parent", Seen: true}
	idle := fact{origin: "parent", supervisor: "parent"}
	active := fact{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseWorking}
	waiting := fact{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseWaiting, waitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal}}
	failed := fact{origin: "parent", supervisor: "parent", doneAt: &now, startError: "failed"}
	canceled := fact{origin: "parent", supervisor: "parent", doneAt: &now, cancelledAt: &now, startError: "failed"}
	completed := fact{origin: "parent", supervisor: "parent", doneAt: &now, phase: assistantwire.TaskPhaseDone}
	for i, tc := range []struct {
		name    string
		facts   []fact
		phase   string
		waiting bool
	}{
		{"ordinary", nil, "done", false},
		{"unstarted supervised todo", []fact{idle}, "done", false},
		{"unstarted with stale wait data", []fact{{origin: "parent", supervisor: "parent", waitState: waiting.waitState}}, "done", false},
		{"dispatched", []fact{active}, "working", false},
		{"dispatch without a runtime phase", []fact{{origin: "parent", supervisor: "parent", hasWork: true}}, "working", false},
		{"unstarted sibling of active work", []fact{idle, active}, "working", false},
		{"failed launch awaiting remedy", []fact{failed}, "working", true},
		{"unstarted sibling of failed launch", []fact{failed, idle}, "working", true},
		{"failure and canceled sibling", []fact{failed, canceled}, "working", true},
		{"active wins over failed launch", []fact{active, failed}, "working", false},
		{"failure before active launch", []fact{failed, active}, "working", false},
		{"failed launch canceled by review", []fact{{supervisor: "parent", doneAt: &now, startError: "failed", supervision: "cancelled"}}, "done", false},
		{"failed launch accepted", []fact{{supervisor: "parent", doneAt: &now, startError: "failed", supervision: "accepted"}}, "done", false},
		{"failed launch canceled by marker", []fact{{supervisor: "parent", doneAt: &now, startError: "failed", doneBy: "cancelled"}}, "done", false},
		{"unsupervised failure", []fact{{origin: "parent", doneAt: &now, startError: "failed"}}, "done", false},
		{"failed attempt canceled", []fact{canceled, active}, "working", false},
		{"cancellation after live task", []fact{active, canceled}, "working", false},
		{"preparing", []fact{{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhasePreparing}}, "working", false},
		{"reported but awaiting review", []fact{{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseDone, supervision: "pending_review"}}, "working", false},
		{"review", []fact{{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseReviewing}}, "working", false},
		{"rework", []fact{{origin: "parent", supervisor: "parent", supervision: "rework"}}, "working", false},
		{"waiting", []fact{waiting}, "working", true},
		{"unstarted sibling of external wait", []fact{waiting, idle}, "working", true},
		{"owner decision", []fact{{origin: "parent", supervisor: "parent", supervision: "needs_user"}}, "working", true},
		{"owner verification", []fact{{origin: "parent", supervisor: "parent", supervision: "user_check"}}, "working", true},
		{"active and parked", []fact{active, {origin: "parent", supervisor: "parent", supervision: "parked"}}, "working", false},
		{"finished", []fact{completed, canceled}, "done", false},
		{"all canceled", []fact{canceled}, "done", false},
		{"plain todo", []fact{{origin: "parent"}}, "done", false},
		{"handed off", []fact{{origin: "parent", supervisor: "another"}}, "done", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := sourceOfFacts(tc.facts)
			gen := uint64(i + 1)
			work := cache.TodoWorkAt(now, gen, src)
			if pending := cache.Supervising("parent", gen, nil); pending != (tc.phase == "working") {
				t.Fatalf("channel work pending = %t, expected conversation phase %s", pending, tc.phase)
			}
			rows := []proto.Session{{Assistant: true, MachineID: "host", SessionID: "parent", Status: proto.StatusDone, State: proto.StateUnread}}
			cache.DecorateAt(rows, now, gen, src, nil)
			fleetinventory.ProjectSupervision(rows, work, nil)
			fleetcountadapt.AttachViews(rows, func(*proto.Session) bool { return false }, nil)
			row := rows[0]
			if v := row.View(); v == nil || string(v.Phase) != tc.phase || row.BackgroundWaiting != tc.waiting || row.BackgroundWorking != (tc.phase == "working") {
				t.Fatalf("view=%+v state=%s background=%v waiting=%v", v, row.State, row.BackgroundWorking, row.BackgroundWaiting)
			}
			if channel.Working(row) || channel.Background(row) != 0 || row.Status != proto.StatusDone {
				t.Fatal("supervision must not occupy the runtime or authorize reading another turn")
			}
			if result := run.Decide(channel.Reading{Answer: "Progress"}, channel.Look{Exists: true, Now: now, Working: channel.Working(row), Background: channel.Background(row)}); result == nil || result.Held || result.Answer != "Progress" {
				t.Fatalf("turn receipt = %+v", result)
			}
		})
	}
}

func TestClearingParkSettlesSupervision(t *testing.T) {
	now := time.Now()
	todo := todobook.Todo{Origin: "origin", Supervision: &todobook.Supervision{
		Supervisor: "parent", State: todobook.ReviewParked,
		Reviews: []todobook.TaskReview{{Verdict: todobook.ReviewParked, At: now}},
	}}
	source := func() convworkapply.TodoSource {
		return sourceOfFacts([]fact{{origin: todo.Origin, supervisor: todo.Supervision.Supervisor, supervision: todo.Supervision.StateOf(todo)}})
	}
	var cache convworkapply.Cache
	parked := cache.TodoWorkAt(now, 1, source())
	if parked["parent"].Phase != proto.WorkBlocked || !cache.Supervising("parent", 1, nil) {
		t.Fatalf("parked work = %+v, want blocked supervision", parked)
	}

	// Clearing an undispatched wait leaves the supervisor and old review on the to-do.
	todo.Supervision.State = ""
	cleared := cache.TodoWorkAt(now, 2, source())
	if _, found := cleared["parent"]; found || cache.Supervising("parent", 2, nil) || cleared["origin"].Running != 1 {
		t.Fatalf("cleared work = %+v, want only the origin count", cleared)
	}
	hosts := map[string]assistantwire.SessionView{"parent": {MachineID: "host"}}
	if changed := fleetinventory.ChangedOriginMachines(parked, cleared, hosts, "", "", ""); len(changed) != 1 || changed[0] != "host" {
		t.Fatalf("clearing the park refreshed %v, want the supervisor's host", changed)
	}
	rows := []proto.Session{{Assistant: true, MachineID: "host", SessionID: "parent", Status: proto.StatusIdle, State: proto.StateIdle}}
	fleetinventory.ProjectSupervision(rows, cleared, hosts)
	if row := rows[0]; row.State != proto.StateIdle || row.BackgroundWorking || row.BackgroundWaiting {
		t.Fatalf("cleared park projected state=%s working=%t waiting=%t", row.State, row.BackgroundWorking, row.BackgroundWaiting)
	}
}

func TestUnstartedSiblingsLeaveSupervisionPhaseUnchanged(t *testing.T) {
	now := time.Now()
	candidates := rapid.SampledFrom([]fact{
		{supervisor: "parent", phase: assistantwire.TaskPhaseWorking},
		{supervisor: "parent", hasWork: true},
		{supervisor: "parent", phase: assistantwire.TaskPhaseWaiting},
		{supervisor: "parent", doneAt: &now, startError: "failed"},
		{supervisor: "parent", supervision: "parked"},
		{supervisor: "parent", supervision: "accepted", doneAt: &now},
		{supervisor: "another", phase: assistantwire.TaskPhaseWorking},
	})
	rapid.Check(t, func(t *rapid.T) {
		var siblings, mixed []fact
		for range rapid.IntRange(1, 12).Draw(t, "count") {
			if rapid.Bool().Draw(t, "unstarted") {
				mixed = append(mixed, fact{origin: "parent", supervisor: "parent"})
				continue
			}
			f := candidates.Draw(t, "sibling")
			siblings = append(siblings, f)
			mixed = append(mixed, f)
		}
		want := convworkapply.TodoWork(now, sourceOfFacts(siblings))["parent"].Phase
		if got := convworkapply.TodoWork(now, sourceOfFacts(mixed))["parent"].Phase; got != want {
			t.Fatalf("adding unstarted to-dos changed parent phase from %q to %q", want, got)
		}
	})
}

func TestSupervisionCacheFollowsLaunchWithoutTodoMutation(t *testing.T) {
	todo := todobook.Todo{ID: "todo", Origin: "parent", Supervision: &todobook.Supervision{Supervisor: "parent"}}
	const generation = 1
	var cache convworkapply.Cache
	starts := taskapp.NewStartClaims()
	starts.OnInFlightChange(cache.Invalidate)
	source := func(fill func(uint64, convworkapply.TodoSource)) {
		fill(generation, sourceOfFacts([]fact{{origin: todo.Origin, supervisor: todo.Supervision.Supervisor,
			hasWork: todo.HasWorkWithoutPhase(starts.InFlight)}}))
	}
	check := func(want bool) {
		t.Helper()
		if got := cache.Supervising("parent", generation, source); got != want {
			t.Fatalf("supervising = %t, want %t", got, want)
		}
	}
	check(false)
	start := starts.TrackPlan(todo.ID, taskapp.StartClaim{}, false, false)
	check(true)
	admission := starts.TrackAdmission(todo.ID)
	starts.Finish(start, proto.Session{}, false)
	check(true)
	starts.Finish(admission, proto.Session{}, false)
	check(false)
}
