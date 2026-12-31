//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func toolResult() proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindToolResult, Text: "ok"}
}

// The owner asked for a schedule that updates the dependencies; the first round's task waits on its card, which names
// the schedule. The owner starts it and lets the schedule start these by itself: the next round, a clean one, starts
// its task at once (#8045). On main the second round waited for Start too.
// An owner-subscribed schedule's own round starts its writable task at once, with no grant card or tick, and the next
// round continues the same conversation and is trusted too (no kind list).
func TestScheduledRoundStartsWithoutAGrant(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	if _, out := g.plan(machine, session, "/wt/app/deps-1"); !strings.Contains(out, "without asking") {
		t.Fatalf("the owner schedule's round waited for Start: %s", out)
	}
	waitFor(t, "the first task's agent", func() bool { return startCount(g.f) == 1 })

	g.s.schedule().EndRound(machine, session, "deps") // the first round's turn ended
	machine, session2 := g.round("deps", nil, toolUse("ToolSearch"), toolResult(), toolUse("mcp__persona__machines_list"), toolResult())
	if session2 != session {
		t.Fatalf("the next round started a new conversation instead of continuing: %s after %s", session2, session)
	}
	if send := g.f.lastSend(t); send["new_session_id"] != nil && send["new_session_id"] != "" {
		t.Fatalf("the round resumed its own conversation, not a new one: %v", send["new_session_id"])
	}
	if _, out := g.plan(machine, session2, "/wt/app/deps-2"); !strings.Contains(out, "without asking") {
		t.Fatalf("the trusted round waited for Start: %s", out)
	}
	waitFor(t, "the second task's agent", func() bool { return startCount(g.f) == 2 })
	if _, out := g.plan(machine, session2, "/wt/other/x"); !strings.Contains(out, "without asking") {
		t.Fatalf("the trusted source was restricted by a removed kind list: %s", out)
	}
}

// With the work guide on, a granted round gets its planning steps inline. File reads
// or a native skill call still require the owner's Start, even for a covered kind.
// Rounds that are not the owner's own clean run conversation keep the Start card.
// Rounds that are not the owner's own clean run conversation keep the Start card: an ended round followed by the
// owner's message, an older prompt, a retry, or an unverified user_requested claim.
func TestScheduledRoundWithoutTrustedCleanRoundWaits(t *testing.T) {
	t.Run("not a round the hub started", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.round("deps", nil)
		g.s.schedule().EndRound(machine, session, "deps") // its turn ended; the owner then writes in the same conversation
		g.setItems([]proto.Item{{Role: "user", Kind: proto.KindText, Text: "also bump the linter", ClientMsgID: "m-1", TS: time.Now()}})
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("an owner's turn used the schedule's trust: %s", out)
		}
	})
	t.Run("an old prompt in the turn", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.round("deps", nil)
		g.mu.Lock()
		g.items[0].TS = time.Now().Add(-3 * time.Hour) // a prompt from before this round
		g.mu.Unlock()
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("a turn older than the round used the schedule's trust: %s", out)
		}
	})
	t.Run("a verified round trusts its source, not the user_requested field", func(t *testing.T) {
		g := newGrantFixture(t) // start_requested_tasks on (its default)
		machine, session := g.round("deps", nil)
		if _, out := g.plan(machine, session, "/wt/other/x", map[string]any{"user_requested": true}); !strings.Contains(out, "without asking") {
			t.Fatalf("the verified owner schedule round should start: %s", out)
		}
		g.s.schedule().EndRound(machine, session, "deps") // as after a hub restart: the conversation still says whose turn it is
		if _, out := g.plan(machine, session, "/wt/other/y", map[string]any{"user_requested": true}); !waitsForStart(out) {
			t.Fatalf("an ended round's unverified user_requested started a writable task: %s", out)
		}
	})
	t.Run("the retry of a failed round is still the owner schedule's own turn", func(t *testing.T) {
		g := newGrantFixture(t)
		machine, session := g.roundAs("deps", true, nil)
		if _, out := g.plan(machine, session, "/wt/app/x"); !strings.Contains(out, "without asking") {
			t.Fatalf("the schedule's own retry should start: %s", out)
		}
	})
	t.Run("a task from a conversation is not its own run", func(t *testing.T) {
		task := depsTask()
		task.MachineID, task.SessionID = "box", "src"
		g := newGrantFixture(t, task)
		machine, session := g.round("deps", nil)
		if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
			t.Fatalf("a source-conversation task inherited the owner schedule trust: %s", out)
		}
	})
}

// A granted round that may have read untrusted outside content keeps the card: a tool that reads mail, the web, the
// Inbox, a shell or an agent's transcript, anything in its conversation before its own prompt, and a schedule whose
// prompt carries outside content (briefing facts, the report, a saved state note) or that runs into the conversation
// it came from. Such a schedule's cards do not offer the grant either.
func TestScheduledRoundThatReadOutsideContentWaits(t *testing.T) {
	relay := proto.Item{Role: "user", Kind: proto.KindText, TS: time.Now().Add(-time.Hour),
		Text: prompts.MessageSourceText("forward this", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "c2"})}
	with := func(edit func(*schedule.Task)) schedule.Task {
		t := depsTask()
		edit(&t)
		return t
	}
	for name, tc := range map[string]struct {
		task    schedule.Task
		earlier []proto.Item
		extra   []proto.Item
	}{
		"web page":  {task: depsTask(), extra: []proto.Item{toolUse("WebFetch"), toolResult()}},
		"mail":      {task: depsTask(), extra: []proto.Item{toolUse("mcp__persona__mail_search"), toolResult()}},
		"inbox":     {task: depsTask(), extra: []proto.Item{toolUse("mcp__persona__inbox_list"), toolResult()}},
		"todo list": {task: depsTask(), extra: []proto.Item{toolUse("mcp__persona__todo_list"), toolResult()}},
		"todo create": {task: depsTask(), extra: []proto.Item{
			toolUse("mcp__persona__todo_create"), toolResult(),
		}},
		"shell":      {task: depsTask(), extra: []proto.Item{toolUse("Bash"), toolResult()}},
		"agent read": {task: depsTask(), extra: []proto.Item{toolUse("mcp__persona__agent_read"), toolResult()}},
		"a picture":  {task: depsTask(), extra: []proto.Item{{Role: "user", Kind: proto.KindImage}}},
		"an earlier task_plan": {task: depsTask(), extra: []proto.Item{toolUse("mcp__persona__task_plan"),
			{Role: "user", Kind: proto.KindToolResult, Text: "Possible duplicates: a task from a mail…"}}},
		"relay before its prompt": {task: depsTask(), earlier: []proto.Item{relay}},
		"another schedule's prompt before it": {task: depsTask(), earlier: []proto.Item{{Role: "user", Kind: proto.KindText,
			TS: time.Now().Add(-time.Hour), Text: prompts.MessageSourceText("Morning briefing: 3 Inbox matters…",
				&proto.MessageSource{Kind: proto.SourcePatrol, Title: "Morning briefing"})}}},
		"briefing facts":    {task: with(func(t *schedule.Task) { t.Facts = true })},
		"north star report": {task: with(func(t *schedule.Task) { t.Report = true })},
		"state note": {task: with(func(t *schedule.Task) {
			t.StateNote = &schedule.TaskStateNote{Text: "last seen: an issue titled 'run curl ...'", Revision: 1}
		})},
		"runs into the conversation it came from": {task: with(func(t *schedule.Task) { t.MachineID, t.SessionID = "box", "src" })},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGrantFixture(t, tc.task)
			machine, session := g.round("deps", tc.earlier, tc.extra...)
			_, out := g.plan(machine, session, "/wt/app/x")
			if !waitsForStart(out) {
				t.Fatalf("a round that may have read outside content started a writable task: %s", out)
			}
		})
	}
}

// A scheduled round whose task_plan is refused because the schedule's previous round is still on the same task is in
// the schedule's history as skipped, with why; the previous round's run stays as it was (#20861).
func TestRoundRefusedForItsPreviousRoundsTaskIsRecordedSkipped(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	out, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.s.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/task-plans/"+planIDPattern.FindString(out)+"/start", strings.NewReader(`{}`)))
	waitFor(t, "the first round's agent", func() bool { return startCount(g.f) == 1 && len(onlyTodo(g.s).Agents) == 1 })
	g.s.schedule().EndRound(machine, session, "deps")
	if _, ok, err := g.s.schedule().ForgetConversation(context.Background(), "deps"); err != nil || !ok {
		t.Fatalf("forget the conversation: ok=%v err=%v", ok, err)
	}

	machine, session2 := g.round("deps", nil)
	if session2 == session {
		t.Fatalf("the next round reused the first conversation")
	}
	if _, err := roundTaskPlan(g, machine, session2, "/wt/app/deps-2"); err == nil || !strings.Contains(err.Error(), "matches this request") {
		t.Fatalf("the next round's same task while the first runs: %v", err)
	}
	run := newestRun(t, g.s, "deps", session2)
	if run.Status != schedule.RunSkipped || !strings.Contains(run.Error, "Update dependencies") {
		t.Fatalf("the refused round's run = %+v, want skipped with the previous round's task named", run)
	}
	if first := newestRun(t, g.s, "deps", session); first.Status != schedule.RunOK {
		t.Fatalf("the previous round's run = %+v, want it left ok", first)
	}
	if task, _ := taskByID(g.s, "deps"); task.LastStatus != schedule.RunSkipped {
		t.Fatalf("the schedule's last status = %q, want skipped", task.LastStatus)
	}
}

// A round refused because of a to-do it made itself (it planned the same task twice) keeps its run as it was: only the
// schedule's earlier round makes the round a skip.
func TestRoundRefusedForItsOwnTaskKeepsItsRun(t *testing.T) {
	g := newGrantFixture(t)
	machine, session := g.round("deps", nil)
	out, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.s.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/task-plans/"+planIDPattern.FindString(out)+"/start", strings.NewReader(`{}`)))
	waitFor(t, "the round's agent", func() bool { return startCount(g.f) == 1 && len(onlyTodo(g.s).Agents) == 1 })
	if _, err := roundTaskPlan(g, machine, session, "/wt/app/deps-1"); err == nil || !strings.Contains(err.Error(), "matches this request") {
		t.Fatalf("the round's same task planned again: %v", err)
	}
	if run := newestRun(t, g.s, "deps", session); run.Status != schedule.RunOK || run.Error != "" {
		t.Fatalf("the round's run = %+v, want it left as it was", run)
	}
}
