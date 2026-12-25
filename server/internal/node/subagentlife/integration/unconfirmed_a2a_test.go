package integration_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A message whose delivery is unconfirmed can stay on the list for good. It holds no other Agent's message back. One that
// still waits does, and so does a relayed one behind it (#41339).
func TestRuntimeA2APassesAnUnconfirmedMessage(t *testing.T) {
	h := newRuntimeQueueHarness(t)
	sent := make(chan string, 4)
	h.mu.Lock()
	h.rtAnswer = func(method string, params json.RawMessage) (any, error) {
		if method != "session.send" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		sent <- p.Text
		return map[string]bool{"ok": true}, nil
	}
	h.mu.Unlock()
	for i, tc := range []struct {
		queued  []string
		relayed uint16
		waits   bool
	}{
		{queued: []string{"in doubt", "still waits"}, waits: true},
		{queued: []string{"in doubt", "relayed"}, relayed: 1, waits: true},
		{queued: []string{"in doubt"}},
	} {
		if err := h.rtPeer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{
			SessionID: "rt-sess-1", Status: proto.StatusIdle, Queued: tc.queued, QueuedRelayed: tc.relayed, Hierarchy: &proto.SessionHierarchy{QueuedUnconfirmed: []int{0}},
		}}}); err != nil {
			t.Fatal(err)
		}
		h.waitSession("the queue published to the hub", func(row proto.Session, ok bool) bool {
			return ok && len(row.Queued) == len(tc.queued) && row.QueuedRelayed == tc.relayed
		})
		err := h.hubPeer.Call(t.Context(), "session.a2a.send", map[string]any{
			"session_id": "rt-sess-1", "text": "From another Agent", "client_msg_id": fmt.Sprintf("a2a-doubt-%d", i),
		}, nil)
		if tc.waits && (rpcErrCode(err) != "a2a_session_busy" || len(sent) != 0) || !tc.waits && (err != nil || len(sent) != 1) {
			t.Errorf("queue %q, %d relayed: err = %v, %d sent", tc.queued, tc.relayed, err, len(sent))
		}
	}
}
