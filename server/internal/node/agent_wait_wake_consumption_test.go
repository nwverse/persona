package node

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestAgentWaitWakeNodeConsumesStableMessageOnce closes the hub-to-node half of the wait wake.
// The hub can redeliver an outbox wake after a lease expiry or retry, but every attempt uses the
// same deterministic client_msg_id. The real Node handler owns the sent-log dedupe; the fake runtime
// stands in for the local Agent runtime and records the final call boundary.
func TestAgentWaitWakeNodeConsumesStableMessageOnce(t *testing.T) {
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, dshHello())
	const sessionID = "worker-wake-once"
	_ = rt.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{"session_id": sessionID, "status": "idle"}},
	})
	waitFor(t, "wake session listed", func() bool {
		_, ok := listed(t, n)[sessionID]
		return ok
	})

	msgID := taskapp.AgentWaitMessageID("todo-node-wake", time.Now().UTC(), "s1@1")
	text := taskapp.AgentWaitWakeText("probe background completion", "hit", "")
	rt.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.items" {
			return map[string]any{"items": []proto.Item{{Role: "user", ClientMsgID: msgID}}}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	base := platformtest.NewBase(t)
	base.HandleCalls(func(ctx context.Context, _ string, method string, params any) (any, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		return n.handle(ctx, method, raw)
	})
	target := proto.Session{MachineID: "box", SessionID: sessionID, Status: proto.StatusIdle}

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- schedule.SendAgentWaitWake(t.Context(), base, target, msgID, text, false)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent wake send: %v", err)
		}
	}

	sent := rt.got("session.send")
	if len(sent) != 1 {
		t.Fatalf("runtime session.send calls=%d, want exactly 1", len(sent))
	}
	var got struct {
		SessionID   string `json:"session_id"`
		ClientMsgID string `json:"client_msg_id"`
		Text        string `json:"text"`
	}
	if err := json.Unmarshal(sent[0], &got); err != nil {
		t.Fatal(err)
	}
	if got.SessionID != sessionID || got.ClientMsgID != msgID || got.Text != text {
		t.Fatalf("runtime wake = %+v, want session=%s id=%s", got, sessionID, msgID)
	}

	// A later hub retry uses the transcript receipt path. The node sees the stable ID already
	// delivered and must not call the runtime a second time.
	if err := schedule.SendAgentWaitWake(t.Context(), base, target, msgID, text, true); err != nil {
		t.Fatalf("receipt-checked retry: %v", err)
	}
	if got := len(rt.got("session.send")); got != 1 {
		t.Fatalf("after receipt-checked retry runtime sends=%d, want 1", got)
	}
}
