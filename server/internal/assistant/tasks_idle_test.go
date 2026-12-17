//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Closing agents idle for a long time (tasks_idle.go).

// An agent of no task, still for long enough, is closed; a task's open agent is not; a resumed one waits first; off
// means never.
func TestIdleAgentIsClosed(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	todo := startedTask(t, s, f) // its agent is s1 of an open task
	doneOff := 0
	setSettings(t, s, func(v *Settings) { v.DoneCloseMinutes = &doneOff })
	free := idleAgent(time.Now().Add(-48 * time.Hour))
	free.SessionID, free.PaneID = "free", "w2:p1"
	taskAgent := idleAgent(time.Now().Add(-48 * time.Hour))
	f.setSessions("box", taskAgent, free)
	refused, seen := taskCloseRefused{}, idleSeen{idlePrimed("box"): time.Now()}

	s.closeIdleAgents(ctx, refused, nil, seen) // first sight after the hub's first list: the clock starts now
	if got := f.retires(); len(got) != 0 {
		t.Fatalf("closed at first sight: %v", got)
	}
	if len(seen) != 3 {
		t.Fatalf("seen %v", seen)
	}
	for k := range seen {
		seen[k] = time.Now().Add(-13 * time.Hour)
	}
	s.closeIdleAgents(ctx, refused, nil, seen)
	if got := f.retires(); len(got) != 1 || got[0] != "free" {
		t.Fatalf("retired %v, want only the agent of no task", got)
	}
	if a := todoNow(s, todo.ID).Agents; len(a) != 1 || a[0].ReleasedAt != nil {
		t.Fatalf("the todo lost its agent: %+v", a)
	}

	// Closed (offline) it is forgotten; switched off nothing closes.
	off := 0
	setSettings(t, s, func(v *Settings) { v.IdleCloseHours = &off })
	seen[[2]string{"box", "free"}] = time.Now().Add(-100 * time.Hour)
	s.closeIdleAgents(ctx, refused, nil, seen)
	if got := f.retires(); len(got) != 1 {
		t.Fatalf("closed while off: %v", got)
	}
}

// The idle clock lives in memory: after a hub restart the first list of a machine counts from each agent's own last
// activity, so an agent still for 13 hours is stopped at once; an agent that starts running after that (resumed) counts
// from when it was seen, however old its last activity.
func TestIdleClockSurvivesAHubRestart(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	still := idleAgent(time.Now().Add(-13 * time.Hour))
	still.SessionID, still.PaneID = "still", "w2:p1"
	f.setSessions("box", still)
	refused, seen := taskCloseRefused{}, idleSeen{} // a fresh hub

	s.closeIdleAgents(ctx, refused, nil, seen)
	if got := f.retires(); len(got) != 1 || got[0] != "still" {
		t.Fatalf("after a restart retired %v, want the agent still for 13h", got)
	}

	// Later a stopped agent is resumed: its last activity is as old, but it has only just started running.
	resumed := idleAgent(time.Now().Add(-13 * time.Hour))
	resumed.SessionID, resumed.PaneID = "resumed", "w3:p1"
	f.setSessions("box", resumed)
	s.closeIdleAgents(ctx, refused, nil, seen)
	if got := f.retires(); len(got) != 1 {
		t.Fatalf("retired a just-resumed agent: %v", got)
	}
	if since := seen[[2]string{"box", "resumed"}]; time.Since(since) > time.Minute {
		t.Fatalf("resumed agent's clock starts at %v, want now", since)
	}
}

// A parked to-do's external wake belongs to the supervisor, not to its completed coding session. Projection phase
// "done" is not completion: DoneAt stays nil and activeBySession remains authoritative while the to-do is open.
func TestDoneCloseOnParkedTodoLeavesNoOrphan(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	todo := startedTask(t, s, f)
	now := time.Now()
	old := now.Add(-13 * time.Hour)
	key := [2]string{"box", "session-a"}
	s.todos.mu.Lock()
	td := s.todos.todos[todo.ID]
	td.Agents[0].SessionID = "session-a"
	delete(s.todos.activeBySession, [2]string{"box", "s1"})
	s.todos.activeBySession[key] = todo.ID
	td.Origin = "conv1"
	td.Phase = assistantwire.TaskPhaseDone
	td.DoneAt = nil
	td.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Until: now.Add(time.Hour)}
	td.Supervision = &Supervision{State: reviewParked, Reviews: []TaskReview{{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), WaitingOn: parkExternalEvent}}}
	s.todos.mu.Unlock()

	if got := s.doneTaskAgents(); len(got) != 0 {
		t.Fatalf("phase=done with done_at=null was treated as completed: %+v", got)
	}
	open, touched, userCheck := s.openTaskOf(key)
	row := idleAgent(old)
	row.Status, row.State, row.SessionID = proto.StatusDone, proto.StateIdle, "session-a"
	if !open || userCheck || idleCloseable(row, old, now, 12*time.Hour, open, touched) {
		t.Fatal("the 13h-idle session lost the recent open-to-do protection")
	}

	f.setSessions("box", row)
	seen := idleSeen{key: old, idlePrimed("box"): now}
	s.closeIdleAgents(ctx, taskCloseRefused{}, nil, seen)
	if got := f.retires(); len(got) != 1 || got[0] != "session-a" {
		t.Fatalf("done tier retired %v, want session-a", got)
	}

	cur, ok := s.openTodoOfAgent("box", "session-a")
	if !ok || cur.ID != todo.ID {
		t.Fatalf("retirement cut the resume link: todo=%q active=%v", todo.ID, ok)
	}

	row.Status, row.PaneID = proto.StatusOffline, ""
	row.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
	f.setSessions("box", row)
	s.orphanWatch(ctx, now.Add(3*time.Minute))
	if o, ok := s.orphanOf(todo.ID); ok {
		t.Fatalf("orphan watch recorded a false orphan: %+v", o)
	}
	if sig, ok := s.orphanSignal(cur); ok {
		t.Fatalf("false orphan could wake the supervisor and repeat dispatch: %+v", sig)
	}

	// An explicit resume starts the same session id, not a replacement or a new to-do.
	resumingNode(f)
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": "session-a", "text": "Continue the same investigation",
		"resume": true, "resume_why": "reuse its transcript and working directory",
	}); err != nil {
		t.Fatalf("resume after parked completion close: %v", err)
	}
	calls := startCalls(f)
	if len(calls) == 0 || calls[len(calls)-1]["resume_session_id"] != "session-a" {
		t.Fatalf("resume did not reuse session-a: %+v", calls)
	}
}
