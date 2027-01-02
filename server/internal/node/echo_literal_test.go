package node

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
)

const echoLiteralText = "<system-reminder>literal user text</system-reminder>"

func echoLiteralRuntime(t *testing.T) (*Node, *runtimeHub, *fakeRuntime) {
	t.Helper()
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, map[string]any{
		"runtime": "pi-literal", "agent": "pi", "name": "pi",
		"caps": map[string]any{"send": true},
	})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": piSID, "status": "idle", "cwd": "/w",
	}}})
	waitFor(t, "the pi runtime's session", func() bool { return n.runtimes.OwnerOf(piSID) != nil })
	return n, hub, host
}

func echoLiteralRuntimeItems() []proto.Item {
	now := time.Now()
	return []proto.Item{
		{ID: "old-reminder#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: "<system-reminder>not the send</system-reminder>"},
		{ID: "old-context#0", Seq: 2, TS: now, Role: "user", Kind: proto.KindText, Text: "<persona-context>not the send</persona-context>"},
		{ID: "old-empty#0", Seq: 3, TS: now, Role: "user", Kind: proto.KindText, Text: ""},
		{ID: "literal#0", Seq: 4, TS: now, Role: "user", Kind: proto.KindText, Text: echoLiteralText},
	}
}

func sendEchoLiteral(t *testing.T, n *Node) {
	t.Helper()
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": piSID, "text": echoLiteralText, "client_msg_id": "literal-client",
	}); err != nil {
		t.Fatal(err)
	}
}

// A pi-shaped runtime push goes through echoedRaw before the hub sees it: unrelated raw items stay unsigned, while
// the exact literal line carries the pending send's id.
func TestEchoLiteralRuntimePush(t *testing.T) {
	n, hub, host := echoLiteralRuntime(t)
	sendEchoLiteral(t, n)
	_ = host.peer.Notify("session.items", map[string]any{
		"session_id": piSID, "to_seq": 4, "items": echoLiteralRuntimeItems(),
	})
	waitFor(t, "the runtime item push", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.items) == 1
	})
	hub.mu.Lock()
	raw := hub.items[0]
	hub.mu.Unlock()
	var push struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(raw, &push); err != nil {
		t.Fatal(err)
	}
	sameTags(t, push.Items, map[string]string{"literal#0": "literal-client"})
}

// The same runtime's session.items response goes through runtimeHandle and echoedRaw, so a page discovers and tags
// the literal line even when there was no push.
func TestEchoLiteralRuntimePage(t *testing.T) {
	n, _, host := echoLiteralRuntime(t)
	sendEchoLiteral(t, n)
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.items" {
			return map[string]any{"to_seq": 4, "items": echoLiteralRuntimeItems()}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": piSID, "limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	sameTags(t, page.Items, map[string]string{"literal#0": "literal-client"})
}

// session.echo carries the pending literal to the hub and session.echoes restores it after a restart; the same raw
// user line is then matched and tagged by the new node.
func TestEchoLiteralRoundTripAfterRestart(t *testing.T) {
	n := &Node{}
	hub := withEchoHub(t, n)
	if err := n.messages().Send("s", "c", echoLiteralText, 0, stream.RuntimePosition(0), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the pending echo", func() bool { return len(hub.got()) == 1 })
	wire, err := json.Marshal(hub.got())
	if err != nil {
		t.Fatal(err)
	}
	n2, _ := testNode(t)
	if _, err := request(t, n2, "session.echoes", map[string]any{"echoes": json.RawMessage(wire)}); err != nil {
		t.Fatal(err)
	}
	items := []proto.Item{{ID: "after-restart#0", Seq: 1, TS: time.Now(), Role: "user", Kind: proto.KindText, Text: echoLiteralText}}
	found := n2.echoes.Match("s", transcriptindex.EchoInRuntime, items)
	if len(found) != 1 || found[0].Line != "after-restart" {
		t.Fatalf("restored echo did not match: %+v", found)
	}
	sameTags(t, n2.echoes.Tag("s", transcriptindex.EchoInRuntime, items), map[string]string{"after-restart#0": "c"})
}
