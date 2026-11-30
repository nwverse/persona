package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The overlap judge deliberately returns no match. Exact titles and declared
// conflicts must not silently fall through to advisory-only duplicate hints.
func TestDoneAgentFollowupWithoutSemanticMatch(t *testing.T) {
	for _, match := range []string{"same title", "same title generic reason", "declared conflict", "matched done Agent"} {
		for _, state := range []string{proto.StateIdle, proto.StateUnread} {
			t.Run(match+"/"+state, func(t *testing.T) {
				s, f, _ := briefService(t, "Add a requirement to the existing feature")
				todo, err := s.createTodo(t.Context(), "Extend the chart comparison", "", "conv1", "")
				if err != nil {
					t.Fatal(err)
				}
				const sid = "original-done-session"
				if err := s.linkTodoAgent(t.Context(), todo.ID, "box", sid, "Chart", "/code/app", "claude"); err != nil {
					t.Fatal(err)
				}
				f.setSessions("box", proto.Session{MachineID: "box", SessionID: sid, Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone, State: state, Capabilities: &proto.SessionCapabilities{Read: true, Send: true, StopCause: proto.StopTaskCompleted}})
				title := "Extend the chart comparison"
				var distinct []TaskDistinctFrom
				if match == "declared conflict" || match == "matched done Agent" {
					title = "Add the next chart comparison"
				}

				distinct = []TaskDistinctFrom{{TodoID: todo.ID, Reason: "Already deployed and awaiting acceptance; this is a new requirement"}}
				if match == "same title" {
					distinct = nil
				}
				// An explicit request already finds the original task even in the old guard.
				// This case independently exposes the done-availability bypass.
				if match == "matched done Agent" {
					err := s.checkDispatchReuse(t.Context(), "conv1", PlanTask{Title: title, DistinctFrom: distinct}, &BriefRequest{Text: todo.ID})
					if err == nil || !strings.Contains(err.Error(), sid) {
						t.Fatalf("done Agent not reusable: %v", err)
					}
					return
				}
				got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"title": title, "prompt": "Inspect the chart requirement", "readonly": true, "distinct_from": distinct}))
				if !refused {
					t.Fatalf("advisory-only dispatch accepted: %s", got)
				}
				for _, word := range []string{todo.ID, sid, "agent_send", "resume=true", "task_scope"} {
					if !strings.Contains(got, word) {
						t.Fatalf("missing %q: %s", word, got)
					}
				}
				if todoCount(s) != 1 || len(f.started()) != 0 {
					t.Fatal("refusal dispatched work")
				}
			})
		}
	}
}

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
	if cur.Supervision.state(cur) == reviewUserCheck || len(cur.Supervision.DoneWhen) != len(criteria) {
		t.Fatalf("not reopened: %+v", cur)
	}
	startsBefore := len(f.started())
	f.setSessions(agent.MachineID, proto.Session{MachineID: agent.MachineID, SessionID: agent.SessionID, Cwd: agent.Cwd, Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread})
	got, refused = tool(t, s, "task_plan", briefTask(map[string]any{"title": todo.Title, "readonly": true, "distinct_from": []TaskDistinctFrom{{TodoID: todo.ID, Reason: "Already deployed and awaiting acceptance; this is a new requirement"}}}))
	if !refused || !strings.Contains(got, agent.SessionID) || !strings.Contains(got, "resume=true") {
		t.Fatalf("post-user_check done Agent bypassed guard: %v %s", refused, got)
	}
	if todoCount(s) != 1 || len(f.started()) != startsBefore {
		t.Fatal("created a replacement task or Agent")
	}
}
