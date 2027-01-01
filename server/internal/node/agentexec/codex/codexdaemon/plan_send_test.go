package codexdaemon

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/proto"
)

// lateLook runs look at the first Err after it is armed.
type lateLook struct {
	context.Context
	armed atomic.Bool
	look  func()
}

func (l *lateLook) Err() error {
	if l.armed.CompareAndSwap(true, false) {
		l.look()
	}
	return l.Context.Err()
}

// A confirmed plan and another session's message are not sent to a thread that works. The plan is looked at again
// together with the start of its turn: a turn begun on the computer right after the check before that still stops it.
func TestCodexRemoteGivesWayToATurn(t *testing.T) {
	for name, want := range map[string]error{"plan": ErrPlanSuperseded, "plan, at the last moment": ErrPlanSuperseded, "another session": codexdesktop.Refusal("a2a_session_busy", "A2A delivery is waiting for a live, idle session")} {
		t.Run(name, func(t *testing.T) {
			n, f, c := speedPane(t)
			id := remoteRaw
			c.mu.Lock()
			th := c.threads[id]
			th.plan = &remotePlan{turn: "planning", item: "plan-1", phoneTurn: true}
			th.ended = "planning"
			th.status = proto.StatusDone
			c.threads[id] = th
			c.mu.Unlock()
			ctx := &lateLook{Context: context.WithValue(t.Context(), codexPlanDecisionKey{}, codexPlanDecision{owner: c, plan: threadOf(c, remoteRaw).plan}),
				look: func() {
					codexRemoteAskEvent(c, "turn/started", map[string]any{"turn": map[string]any{"id": "computer"}})
				}}
			f.Responds(func(method string, p map[string]any) (any, bool) {
				ctx.armed.Store(method == "thread/read" && p["includeTurns"] == true)
				return codexRemotePlanRead("idle", "planning"), method == "thread/read"
			})
			if want != ErrPlanSuperseded {
				ctx.Context = context.WithValue(t.Context(), idleKey{}, false)
			}
			if name != "plan, at the last moment" {
				ctx.look()
			}
			if err := n.Send(ctx, id, "go on", nil); err == nil || err.Error() != want.Error() || f.Count("turn/start")+f.Count("turn/steer")+f.Count("thread/queue/add") != 0 {
				t.Fatalf("the thread's turn was not left alone: %v", err)
			}
		})
	}
}

type idleKey struct{}

func codexRemoteAskEvent(c *Remote, method string, params map[string]any) {
	params["threadId"] = remoteRaw
	data, _ := json.Marshal(params)
	c.message(agentexec.CodexMessage{Method: method, Params: data})
}

func codexRemotePlanRead(status, latest string) map[string]any {
	turns := []map[string]string{{"id": "planning", "status": "completed"}}
	if latest != "planning" {
		turns = append(turns, map[string]string{"id": latest, "status": "completed"})
	}
	return map[string]any{"thread": map[string]any{"id": remoteRaw, "status": map[string]string{"type": status}, "turns": turns}}
}
