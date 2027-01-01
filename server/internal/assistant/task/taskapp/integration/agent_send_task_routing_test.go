package integration_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// routingIntegTaskIDRE extracts the to-do id from the "It is now your task <id>" receipt.
var routingIntegTaskIDRE = regexp.MustCompile(`task (todo_\w+)`)

// routingIntegService seeds the assistant setting for one orchestration tier and returns the service plus its hub.
func routingIntegService(t *testing.T, policy string) (*assistant.Service, *resumeFakeHub) {
	t.Helper()
	pg := openIsolatedManagerDB(t)
	if err := pg.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "conv1",
		"orchestration_policy": policy,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newResumeFakeHub()
	hub.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/u/.persona/assistant",
	})
	// A long-lived agent the main conversation did not hand out (the root "secretary" fixture).
	hub.setSessions("box", proto.Session{
		SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude",
		Title: "秘书", Status: proto.StatusIdle, State: proto.StateIdle,
	})
	svc := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return pg },
		Logf:  func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })
	return svc, hub
}

// routingIntegAgentSends counts session.send records addressed to the given agent session.
func routingIntegAgentSends(hub *resumeFakeHub, sessionID string) int {
	n := 0
	for _, params := range hub.sends {
		if sid, _ := params["session_id"].(string); sid == sessionID {
			n++
		}
	}
	return n
}

// Guided and autonomous orchestration handle the same form fields the same way: a differently titled task is sent
// under the current to-do with a note in both tiers (only permission boundaries differ).
func TestRoutingIntegTitleMismatchParityAcrossPolicies(t *testing.T) {
	for _, policy := range []string{"guided", "autonomous"} {
		t.Run(policy, func(t *testing.T) {
			s, hub := routingIntegService(t, policy)
			send := func(title string) string {
				t.Helper()
				res, err := runToolJSON(t, s, "conv1", "agent_send", map[string]any{
					"machine": "box", "session_id": "sec00001", "text": "do it",
					"task": map[string]any{"title": title},
				})
				if err != nil {
					t.Fatalf("title %q refused under %s: %v", title, policy, err)
				}
				return res
			}

			first := send("周报")
			match := routingIntegTaskIDRE.FindStringSubmatch(first)
			if match == nil {
				t.Fatalf("%s: first receipt missing the task id: %s", policy, first)
			}
			id := match[1]

			res := send("另一件事")
			if !strings.Contains(res, "already working on your task "+id) {
				t.Fatalf("%s: routing note missing: %s", policy, res)
			}
			if n := routingIntegAgentSends(hub, "sec00001"); n != 2 {
				t.Fatalf("%s: sent %d messages, want 2", policy, n)
			}
		})
	}
}
