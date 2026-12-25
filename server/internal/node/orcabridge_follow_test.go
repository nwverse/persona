package node

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// What happens in an Orca chat the hub watches comes to it unasked (#41424), each push going on from the one before: the
// message an app sent, once, as the one it sent, and the reply. Without a hub nobody watches.
func TestOrcaBridgeFollowsAWatchedChat(t *testing.T) {
	o, j := orcaisotest.NewChats(t), orcarttest.NewJournal("ep-1")
	words := func(role, text string) orcarttest.Params {
		return orcarttest.Params{"kind": "message", "role": role, "blocks": []any{orcarttest.Params{"type": "text", "text": text}}}
	}
	o.Fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		if p["sessionId"] != orcaisotest.CodexID {
			return orcarttest.Fail{Code: "agent_session_identity_required"}
		}
		reply := j.History(p)
		reply["providerSession"] = orcarttest.Params{"key": "session_id", "id": orcaisotest.CodexThread}
		for _, row := range reply["page"].(orcarttest.Params)["items"].([]any) {
			row.(orcarttest.Params)["observedAt"] = time.Now().UnixMilli() // the node knows its message by the time, too
		}
		return reply
	})
	sent := make(chan string, 1)
	o.Fake.Handle("agentSession.send", func(p orcarttest.Params) any {
		id := p["envelope"].(orcarttest.Params)["clientOperationId"].(string)
		j.Submit(id, p["body"].(orcarttest.Params))
		sent <- id
		return orcarttest.Params{"ok": true, "value": orcarttest.Params{}}
	})
	j.Write("a-0", words("assistant", "What next?"))
	n, hub := orcaBridgeNodeOn(t, o)
	waitFor(t, "the chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.CodexID]; return ok })
	call := func(method string, params map[string]any) {
		t.Helper()
		params["session_id"] = orcaisotest.CodexID
		if _, err := nodeCall(t, n, method, params); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	call("session.watch", map[string]any{"since_seq": 0})
	call("session.send", map[string]any{"text": "Move the port", "client_msg_id": "m-1"})
	j.HandOver(<-sent)
	j.Write("a-1", words("assistant", "Moved."))

	var items []proto.Item
	waitFor(t, "the reply", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		at := 1
		items = nil
		for _, raw := range hub.items {
			var p struct {
				SessionID string       `json:"session_id"`
				Items     []proto.Item `json:"items"`
				History   string       `json:"history"`
				FromSeq   int          `json:"from_seq"`
				ToSeq     int          `json:"to_seq"`
			}
			if err := json.Unmarshal(raw, &p); err != nil || p.SessionID != orcaisotest.CodexID || p.History != "orca:ep-1" || p.FromSeq != at {
				t.Fatalf("a push after %d: %s", at, raw)
			}
			at, items = p.ToSeq, append(items, p.Items...)
		}
		return at == 4
	})
	if len(items) != 2 || items[0].Text != "Move the port" || items[0].ClientMsgID != "m-1" || items[0].Seq != 3 || items[1].Text != "Moved." {
		t.Fatalf("pushed %+v", items)
	}
	local := orcaBridgeLocal{runtime: n.runtimeHost}
	if !local.Watched(orcaisotest.CodexID) || local.Watched(orcaisotest.ChatUUID) {
		t.Error("the bridge does not know which chats the hub has open")
	}
	n.runtimes.resetWatches() // as when the hub is gone
	if local.Watched(orcaisotest.CodexID) {
		t.Error("a chat is watched without a hub")
	}
}
