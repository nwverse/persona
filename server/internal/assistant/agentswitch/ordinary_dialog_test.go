package agentswitch

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A queued switch for a terminal that reports StatusBlocked with no pending card is dropped: the unattended queue keeps
// its blocked-status race guard (blockedAwaitingCard) until the card may appear. The manual switch path does not consult
// the status (covered by the service integration test), and the other queue outcomes are unchanged: a real card drops an
// idle agent too, and an idle agent is carried out.
func TestQueueDropsABlockedSessionWithoutACard(t *testing.T) {
	blocked := agent("s1", "sub", proto.StatusBlocked)
	blocked.State = proto.StateIdle
	now := time.Now().UTC()

	t.Run("blocked status alone drops the queued switch", func(t *testing.T) {
		h := newHost(t)
		h.SetSessions("mac", blocked)
		var q Queue
		q.SeedQueueForTest(true, map[string]queuedSwitch{
			"mac/s1": {Machine: "mac", Session: "s1", Launcher: "work", From: "sub", At: now},
		}, nil, nil)
		newComponent(h, &q).runSwitchQueue(context.Background(), "mac")

		if _, items, _, _ := q.QueueStateForTest(); len(items) != 0 {
			t.Fatalf("blocked session's queued switch was kept: %+v", items)
		}
		if got := newComponent(h, &q).QueuedLauncher("mac", "s1"); got != "" {
			t.Fatalf("QueuedLauncher = %q, want empty", got)
		}
		if calls := h.nodeCalls(); len(calls) != 0 {
			t.Fatalf("the blocked switch reached the node: %+v", calls)
		}
		var dropped bool
		for _, line := range h.Logs() {
			if strings.Contains(line, "dropped: has an unresolved approval or question") {
				dropped = true
			}
		}
		if !dropped {
			t.Fatalf("missing the unresolved-approval drop log: %v", h.Logs())
		}
	})

	t.Run("an unresolved approval drops an idle session as before", func(t *testing.T) {
		h := newHost(t)
		idle := agent("s2", "sub", proto.StatusIdle)
		h.SetSessions("mac", idle)
		h.cards = []proto.Interaction{{MachineID: "mac", SessionID: "s2"}}
		var q Queue
		q.SeedQueueForTest(true, map[string]queuedSwitch{
			"mac/s2": {Machine: "mac", Session: "s2", Launcher: "work", From: "sub", At: now},
		}, nil, nil)
		newComponent(h, &q).runSwitchQueue(context.Background(), "mac")

		if _, items, _, _ := q.QueueStateForTest(); len(items) != 0 {
			t.Fatalf("unresolved approval's queued switch was kept: %+v", items)
		}
		if calls := h.nodeCalls(); len(calls) != 0 {
			t.Fatalf("the unresolved switch reached the node: %+v", calls)
		}
	})

	t.Run("an idle session with nothing pending is carried out", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHost(t)
			h.SetSessions("mac", agent("s3", "sub", proto.StatusIdle))
			var q Queue
			q.SeedQueueForTest(true, map[string]queuedSwitch{
				"mac/s3": {Machine: "mac", Session: "s3", Launcher: "work", From: "sub", At: now},
			}, nil, nil)
			newComponent(h, &q).runSwitchQueue(context.Background(), "mac")
			synctest.Wait()

			if _, items, _, _ := q.QueueStateForTest(); len(items) != 0 {
				t.Fatalf("idle switch was left queued: %+v", items)
			}
			equal(t, "node calls", h.nodeCalls(), []nodeCall{
				{"mac", assistantwire.DeviceSessionModes, map[string]any{"session_id": "s3", "launcher": "work", "from": "sub"}},
				{"mac", assistantwire.DeviceSessionSwitch, map[string]any{"session_id": "s3"}},
			})
		})
	})
}

// A batch switch does not refuse an agent at a dialog without a card: it waits in the queue and reaches no node.
func TestBatchSwitchQueuesABlockedAgentWithoutACard(t *testing.T) {
	h := newHost(t)
	blocked := agent("s1", "sub", proto.StatusBlocked)
	blocked.State = proto.StateNeedsYou
	h.SetSessions("mac", blocked)
	in := args(t, map[string]any{"launcher": "work", "agents": []map[string]any{{"machine": "mac", "session_id": "s1"}}})
	got, err := newComponent(h, &Queue{}).AgentsSwitch(context.Background(), "server", "conv1", in)
	if err != nil || !strings.Contains(got, "1 queued") || len(h.nodeCalls()) != 0 {
		t.Fatalf("batch switch = %q, err = %v, calls = %+v", got, err, h.nodeCalls())
	}
}
