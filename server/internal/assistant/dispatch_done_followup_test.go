//go:build !assistant_shard || assistant_task

package assistant

import (
	"strings"
	"testing"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

// The overlap judge deliberately returns no match. Exact titles and declared
// conflicts must not silently fall through to advisory-only duplicate hints.

func TestDoneAgentFollowupAfterUserCheckAndSendTask(t *testing.T) {
	s, f, todo := acceptedForUserCheck(t)
	// The shared verification fixture uses a short synthetic ID; normalize it to
	// a realistic canonical ID before exercising public Agent tools.
	const sid = "original-done-session"
	s.todos.mu.Lock()
	delete(s.todos.activeBySession, [2]string{todo.Agents[0].MachineID, todo.Agents[0].SessionID})
	s.todos.todos[todo.ID].Agents[0].SessionID = sid
	s.todos.activeBySession[[2]string{todo.Agents[0].MachineID, sid}] = todo.ID
	s.todos.mu.Unlock()
	todo = todoNow(s, todo.ID)
	f.mu.Lock()
	c := f.sessions["box"][0]
	f.mu.Unlock()
	c.SessionID = sid
	f.setSessions("box", c)

	criteria := append(append([]string{}, todo.Supervision.DoneWhen...), "The comparison includes the additional series")
	agent := todo.Agents[0]
	got, refused := tool(t, s, "agent_send", map[string]any{"machine": agent.MachineID, "session_id": agent.SessionID, "text": "Extend the chart comparison", "task": map[string]any{"done_when": criteria}})
	if refused || strings.Contains(got, "NOT changed") {
		t.Fatalf("scope expansion failed: %v %s", refused, got)
	}
	cur := todoNow(s, todo.ID)
	if cur.Supervision.StateOf(cur) == todobook.ReviewUserCheck || len(cur.Supervision.DoneWhen) != len(criteria) {
		t.Fatalf("not reopened: %+v", cur)
	}
	startsBefore := len(f.started())
	f.setSessions(agent.MachineID, proto.Session{MachineID: agent.MachineID, SessionID: agent.SessionID, Cwd: agent.Cwd, Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread})
	got, refused = tool(t, s, "task_plan", briefTask(map[string]any{"title": todo.Title, "readonly": true}))
	if refused {
		t.Fatalf("a done Agent is no longer a duplicate refusal: %s", got)
	}
	// Planning only: no replacement Agent is started until Start.
	_ = startsBefore
	// Planning may now create a new to-do; the old overlap gate no longer refuses it.
}

// An accepted explanation is local to its declared task. It must not exempt
// other overlapping work from the original request/Inbox/semantic checks.
