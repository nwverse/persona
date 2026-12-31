package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestAssistantViewStopRepairsOnlyOnceAndBeforeReportingCompletion(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		owned, active, report bool
		agent, reason         string
		fail, badReply        bool
		checks, stops         int64
		block                 bool
	}{
		{name: "invalid", owned: true, reason: "修正 fallback", checks: 1, block: true},
		{name: "retry", owned: true, active: true, reason: "修正 fallback", stops: 1},
		{name: "ordinary", reason: "修正 fallback", stops: 1},
		{name: "subagent", owned: true, agent: "worker", reason: "修正 fallback", stops: 1},
		{name: "report-only", owned: true, report: true, reason: "修正 fallback"},
		{name: "accepted", owned: true, checks: 1, stops: 1},
		{name: "unavailable", owned: true, fail: true, checks: 1, stops: 1},
		{name: "wrong-reply-type", owned: true, badReply: true, checks: 1, stops: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			var checks, stops atomic.Int64
			var sid string
			n.setOnRequest(func(_ context.Context, method string, raw json.RawMessage) (any, bool, error) {
				if method != assistantwire.MethodViewCheck {
					return nil, false, nil
				}
				checks.Add(1)
				var input assistantwire.ViewCheckRequest
				if json.Unmarshal(raw, &input) != nil || input.SessionID != sid || input.Message != "```persona-view\ninvalid\n```" {
					t.Errorf("unexpected view check: %s (%s)", method, string(raw))
				}
				if tc.fail {
					return nil, true, errors.New("check unavailable")
				}
				if tc.badReply {
					return json.RawMessage(`{"reason":42}`), true, nil
				}
				return assistantwire.ViewCheckResponse{Reason: tc.reason}, true, nil
			})
			n.mu.Lock()
			n.heard = func(name, params string) {
				if name == "hook.event" {
					var event struct{ Event string }
					if json.Unmarshal([]byte(params), &event) == nil && event.Event == "Stop" {
						stops.Add(1)
					}
				}
			}
			n.mu.Unlock()
			n.configure()
			if tc.owned {
				sid, _ = n.startClaude()
				n.until("assistant registered", func() bool {
					_, ok := n.node.Assistants().Current(sid)
					return ok
				})
			} else {
				sid = "11111111-1111-4111-8111-111111111111"
			}

			raw, err := json.Marshal(hookwire.Input{
				HookEventName:        "Stop",
				SessionID:            wireids.SessionID(sid),
				AgentID:              hookwire.AgentID(tc.agent),
				StopHookActive:       tc.active,
				LastAssistantMessage: "```persona-view\ninvalid\n```",
			})
			if err != nil {
				t.Fatal(err)
			}
			hookPath := filepath.Join(filepath.Dir(n.socket), "hook.sock")
			resp, err := nodeclient.DialAt(n.ctx, hookPath, nodeclient.Request{
				Kind:       "hook",
				Input:      raw,
				ReportOnly: tc.report,
			})
			if err != nil {
				t.Fatalf("hook.sock: %v", err)
			}
			var decoded struct {
				Output map[string]any `json:"output"`
			}
			if err := json.Unmarshal(resp, &decoded); err != nil {
				t.Fatalf("decode hook response %s: %v", resp, err)
			}
			if tc.block {
				if decoded.Output["decision"] != "block" || decoded.Output["reason"] != tc.reason {
					t.Fatalf("repair output = %v", decoded.Output)
				}
			} else if decoded.Output != nil {
				t.Fatalf("unexpected repair output = %v", decoded.Output)
			}
			if tc.stops > 0 {
				n.until("accepted Stop event", func() bool { return stops.Load() == tc.stops })
			}
			if checks.Load() != tc.checks || stops.Load() != tc.stops {
				t.Fatalf("checks=%d stops=%d, want %d/%d", checks.Load(), stops.Load(), tc.checks, tc.stops)
			}
		})
	}
}
