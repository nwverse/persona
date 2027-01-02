package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newFullNode(t *testing.T, openErr error) *termNode {
	t.Helper()
	fn := &termNode{}
	record := func(event string, params json.RawMessage) {
		fn.mu.Lock()
		defer fn.mu.Unlock()
		fn.log = append(fn.log, event+" "+string(params))
	}
	peer, _ := testRPCPair(t, nil, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		record(method, params)
		if method == "herdr.client.open" && openErr != nil {
			return nil, openErr
		}
		return map[string]any{}, nil
	}, record)
	h := withHubRoster(&Hub{logger: log.New(io.Discard, "", 0)}, map[string]*Machine{}, nil)
	m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
	m.peer = peer
	h.reg().PutMachine(m.cfg.ID, m)
	fn.hub = h
	return fn
}
func (fn *termNode) nothingMore(t *testing.T, n int) {
	t.Helper()
	time.Sleep(60 * time.Millisecond)
	fn.mu.Lock()
	defer fn.mu.Unlock()
	requireThat(t, len(fn.log) == n, "node log %q, want %d entries", fn.log, n)
}
func told(c *client) []map[string]any {
	var out []map[string]any
	for {
		select {
		case b := <-c.out:
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			if s, _ := m["type"].(string); strings.HasPrefix(s, "herdr_") {
				out = append(out, m)
			}
		default:
			return out
		}
	}
}
func awaitTold(t *testing.T, c *client, n int) []map[string]any {
	t.Helper()
	var got []map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for len(got) < n && time.Now().Before(deadline) {
		got = append(got, told(c)...)
		time.Sleep(5 * time.Millisecond)
	}
	requireThat(t, len(got) >= n, "told %v, want %d messages", got, n)
	return got
}
func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
func nodeID(t *testing.T, h *Hub) string {
	t.Helper()
	h.fulls.mu.Lock()
	defer h.fulls.mu.Unlock()
	requireThat(t, len(h.fulls.byNode) == 1, "%d views, want 1", len(h.fulls.byNode))
	for k := range h.fulls.byNode {
		return k
	}
	return ""
}
func views(h *Hub) int {
	h.fulls.mu.Lock()
	defer h.fulls.mu.Unlock()
	return len(h.fulls.byNode)
}
func queueViewCount(c *client) int { return c.terminal.ViewCount() }
func dataMsg(id string, data string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"client_id": id, "data": data})
	return b
}
func TestHerdrViewNeedsAFullDevice(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	answer, full := termClient(h, roleAnswer), termClient(h, roleFull)
	say(h, answer, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 100, "rows": 30})
	got := awaitTold(t, answer, 1)
	requireThat(t, got[0]["type"] == "herdr_end" && got[0]["code"] == "forbidden" && strings.Contains(fmt.Sprint(got[0]["error"]), "full device"), "an answer-only device was told %v", got)
	requireThat(t, views(h) == 0, "a view was made for a device that may not open one")
	fn.nothingMore(t, 0) // the node was never asked
	say(h, full, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "session_id": "pane:w1:p2", "cols": 100, "rows": 30, "focus": true})
	log := fn.await(t, 1)
	requireThat(t, strings.HasPrefix(log[0], "herdr.client.open ") && strings.Contains(log[0], `"cols":100`) &&
		strings.Contains(log[0], `"session_id":"pane:w1:p2"`) && strings.Contains(log[0], `"focus":true`), "node log = %q", log)
	m := awaitTold(t, full, 1)[0]
	requireThat(t, m["type"] == "herdr_state" && m["state"] == "open" && m["id"] == "v1", "told %v", m)
}
func TestHerdrViewRejectsBadRequests(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	full := termClient(h, roleFull)
	for _, bad := range []map[string]any{
		{"type": "herdr_open", "machine_id": "m1", "id": "", "cols": 80, "rows": 24},
		{"type": "herdr_open", "machine_id": "m1", "id": strings.Repeat("x", 65), "cols": 80, "rows": 24},
		{"type": "herdr_open", "machine_id": "m1", "id": "v", "cols": 0, "rows": 24},
		{"type": "herdr_open", "machine_id": "m1", "id": "v", "cols": 80, "rows": fullMaxRows + 1},
		{"type": "herdr_open", "machine_id": "nowhere", "id": "v", "cols": 80, "rows": 24},
	} {
		say(h, full, bad)
		got := awaitTold(t, full, 1)
		requireThat(t, got[0]["type"] == "herdr_end", "%v was told %v", bad, got)
	}
	requireThat(t, views(h) == 0, "a bad request made a view")
	fn.nothingMore(t, 0)
}
func TestHerdrViewRelaysBothWays(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a := termClient(h, roleFull)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 100, "rows": 30})
	fn.await(t, 1)
	awaitTold(t, a, 1) // herdr_state
	id := nodeID(t, h)
	h.onHerdrClientData("m1", dataMsg(id, b64("hello")))
	h.onHerdrClientData("m9", dataMsg(id, b64("from another machine's node"))) // a node reaches only its own machine's views
	h.onHerdrClientData("m1", dataMsg("hc_nobody", b64("nobody's")))
	got := awaitTold(t, a, 1)
	requireThat(t, len(got) == 1 && got[0]["type"] == "herdr_data" && got[0]["id"] == "v1" && got[0]["data"] == b64("hello"), "told %v", got)
	say(h, a, map[string]any{"type": "herdr_input", "id": "v1", "data": "ls\r"})
	say(h, a, map[string]any{"type": "herdr_input", "id": "v1", "b64": b64("\x1b[M")})
	say(h, a, map[string]any{"type": "herdr_resize", "id": "v1", "cols": 90, "rows": 25})
	say(h, a, map[string]any{"type": "herdr_resize", "id": "v1", "cols": 0, "rows": 25}) // not a size
	say(h, a, map[string]any{"type": "herdr_ack", "id": "v1", "bytes": 5})
	say(h, a, map[string]any{"type": "herdr_ack", "id": "v1", "bytes": 999}) // more than was given: held at what the app acked before
	say(h, a, map[string]any{"type": "herdr_close", "id": "v1"})
	log := fn.await(t, 7)
	want := []string{
		fmt.Sprintf(`herdr.client.input {"client_id":%q,"data":"ls\r"}`, id),
		fmt.Sprintf(`herdr.client.input {"b64":%q,"client_id":%q}`, b64("\x1b[M"), id),
		fmt.Sprintf(`herdr.client.resize {"client_id":%q,"cols":90,"rows":25}`, id),
		fmt.Sprintf(`herdr.client.ack {"bytes":5,"client_id":%q}`, id),
		fmt.Sprintf(`herdr.client.ack {"bytes":5,"client_id":%q}`, id),
		fmt.Sprintf(`herdr.client.close {"client_id":%q}`, id),
	}
	requireThat(t, fmt.Sprint(log[1:]) == fmt.Sprint(want), "node log\n %q\nwant\n %q", log[1:], want)
	requireThat(t, views(h) == 0, "the view outlived its close")
	say(h, a, map[string]any{"type": "herdr_input", "id": "v1", "data": "x"})
	h.onHerdrClientData("m1", dataMsg(id, b64("late")))
	fn.nothingMore(t, 7)
	requireEqual(t, len(told(a)), 0, "told after close")
}
func TestHerdrViewIsOnlyReachableByItsOwner(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a, b := termClient(h, roleFull), termClient(h, roleFull)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 100, "rows": 30})
	fn.await(t, 1)
	say(h, b, map[string]any{"type": "herdr_input", "id": "v1", "data": "rm -rf"})
	say(h, b, map[string]any{"type": "herdr_resize", "id": "v1", "cols": 10, "rows": 10})
	say(h, b, map[string]any{"type": "herdr_ack", "id": "v1", "bytes": 1})
	say(h, b, map[string]any{"type": "herdr_close", "id": "v1"})
	fn.nothingMore(t, 1)
	requireThat(t, views(h) == 1, "another connection closed the view")
	say(h, b, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 80, "rows": 24})
	fn.await(t, 2)
	requireThat(t, views(h) == 2, "%d views, want 2", views(h))
}
func TestHerdrViewCapsPerConnectionAndRefusesDuplicates(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a := termClient(h, roleFull)
	a.terminal = socketflow.NewTerminalQueue(16, 4096, &h.traffic.flow)
	for i := 0; i < fullPerClient; i++ {
		say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": fmt.Sprint("v", i), "cols": 80, "rows": 24})
	}
	fn.await(t, fullPerClient)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v0", "cols": 80, "rows": 24})
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "extra", "cols": 80, "rows": 24})
	var ends []map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for len(ends) < 2 && time.Now().Before(deadline) {
		for _, m := range told(a) {
			if m["type"] == "herdr_end" {
				ends = append(ends, m)
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	requireThat(t, len(ends) == 2 && ends[0]["code"] == "bad_request" && ends[1]["code"] == "too_many", "ends = %v", ends)
	before := queueViewCount(a)
	for range 8 {
		say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v0", "cols": 80, "rows": 24})
		say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "extra", "cols": 80, "rows": 24})
	}
	requireThat(t, queueViewCount(a) == before, "refused opens retained queue views: before=%d after=%d", before, queueViewCount(a))
	fn.nothingMore(t, fullPerClient)
}
func TestHerdrViewEndsWhenTheNodeCannot(t *testing.T) {
	for name, tc := range map[string]struct {
		err         error
		unsupported bool
		code        string
	}{
		"old node":        {&rpc.Error{Code: "", Message: "unknown method herdr.client.open"}, true, ""},
		"no herdr":        {&rpc.Error{Code: "", Message: "unsupported: this machine has no host that can run a full client"}, true, ""},
		"machine is full": {&rpc.Error{Code: "too_many", Message: "this computer already runs 4 full herdr views"}, false, "too_many"},
	} {
		t.Run(name, func(t *testing.T) {
			fn := newFullNode(t, tc.err)
			h := fn.hub
			a := termClient(h, roleFull)
			say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 80, "rows": 24})
			got := awaitTold(t, a, 1)
			requireThat(t, got[0]["type"] == "herdr_end" && (got[0]["unsupported"] == true) == tc.unsupported && fmt.Sprint(got[0]["code"]) == fmt.Sprint(orNil(tc.code)), "told %v", got)
			requireThat(t, views(h) == 0, "a refused view stays registered")
		})
	}
}
func orNil(s string) any { return map[bool]any{true: nil, false: s}[s == ""] }
func TestHerdrViewBackpressure(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a := termClient(h, roleFull)
	a.out = make(chan []byte, 4096)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 80, "rows": 24})
	fn.await(t, 1)
	id := nodeID(t, h)
	chunk := strings.Repeat("a", 32<<10)
	sent := 0
	for i := 0; i < 64; i++ { // 2 MiB in all
		h.onHerdrClientData("m1", dataMsg(id, b64(chunk)))
		sent += len(chunk)
		say(h, a, map[string]any{"type": "herdr_ack", "id": "v1", "bytes": sent})
	}
	requireThat(t, views(h) == 1, "the view ended though the browser kept acknowledging")
	for i := 0; i < fullHubWindow/len(chunk)+2 && views(h) == 1; i++ {
		h.onHerdrClientData("m1", dataMsg(id, b64(chunk)))
	}
	requireThat(t, views(h) == 0, "a browser that never acks was not cut off")
	var end map[string]any
	for _, m := range told(a) {
		if m["type"] == "herdr_end" {
			end = m
		}
	}
	requireThat(t, end != nil && strings.Contains(fmt.Sprint(end["error"]), "behind"), "end = %v", end)
	log := fn.await(t, 1+64+1)
	last := log[len(log)-1]
	requireThat(t, strings.HasPrefix(last, "herdr.client.close "), "node's last message = %q", last)
}
func TestHerdrViewEndsWhenTheBrowsersQueueIsFull(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a := termClient(h, roleFull)
	a.out = make(chan []byte, 8)
	a.terminal = socketflow.NewTerminalQueue(1, 1024, &h.traffic.flow)
	for _, id := range []string{"v1", "v2"} {
		say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": id, "cols": 80, "rows": 24})
	}
	fn.await(t, 2)
	h.fulls.mu.Lock()
	first, second := a.fullViews["v1"].nodeID, a.fullViews["v2"].nodeID
	h.fulls.mu.Unlock()
	for range 3 {
		h.onHerdrClientData("m1", dataMsg(first, b64("x")))
	}
	requireThat(t, views(h) == 1 && !a.dropped.Load(), "one slow view closed its sibling or the app")
	h.onHerdrClientData("m1", dataMsg(second, b64("survivor")))
	raw, ok := a.terminal.Pop()
	requireThat(t, ok && strings.Contains(string(raw), b64("survivor")), "sibling frame = %s", raw)
	requireThat(t, a.queue([]byte(`{"type":"interaction"}`)), "terminal overflow rejected chat")
	got := h.traffic.flow.Snapshot()
	requireThat(t, got.FullAbortTotal == 1 && got.TerminalViewAbortsTotal == 1 && got.DropSlowTotal == 0, "counters = %+v", got)
	fn.await(t, 3) // both opens and the first view's independent close
}
func TestHerdrViewGoesWithItsConnectionItsMachineAndItsClient(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a, b := termClient(h, roleFull), termClient(h, roleFull)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 80, "rows": 24})
	say(h, b, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 80, "rows": 24})
	fn.await(t, 2)
	told(a)
	told(b)
	a.terminal = socketflow.NewTerminalQueue(4, 4096, &h.traffic.flow)
	aNode := a.fullViews["v1"].nodeID
	a.terminal.Open("h\x00" + aNode)
	h.onHerdrClientData("m1", dataMsg(aNode, b64("discard on close")))
	h.fullDrop(a)
	frames, _ := a.terminal.Depth()
	requireThat(t, frames == 0 && queueViewCount(a) == 0, "client close retained terminal state")
	log := fn.await(t, 3)
	requireThat(t, strings.HasPrefix(log[2], "herdr.client.close ") && views(h) == 1, "node log %q, %d views", log, views(h))
	id := nodeID(t, h)
	b.terminal = socketflow.NewTerminalQueue(4, 4096, &h.traffic.flow)
	b.terminal.Open("h\x00" + id)
	for _, tail := range []string{"tail one", "tail two"} {
		h.onHerdrClientData("m1", dataMsg(id, b64(tail)))
	}
	h.onHerdrClientEnd("m1", json.RawMessage(fmt.Sprintf(`{"client_id":%q,"error":"herdr client exited: 1"}`, id)))
	for _, want := range []string{"tail one", "tail two"} {
		raw, ok := b.terminal.Pop()
		requireThat(t, ok, "node end discarded tail frame %q", want)
		var data herdrDataPush
		requireNoError(t, json.Unmarshal(raw, &data))
		requireThat(t, data.Type == "herdr_data" && data.Data == b64(want), "tail frame = %v, want %q", data, want)
	}
	raw, ok := b.terminal.Pop()
	requireThat(t, ok, "node end did not queue herdr_end after the tail")
	var end map[string]any
	requireNoError(t, json.Unmarshal(raw, &end))
	requireThat(t, end["type"] == "herdr_end" && end["id"] == "v1" && end["error"] == "herdr client exited: 1", "end = %v", end)
	frames, _ = b.terminal.Depth()
	requireThat(t, frames == 0 && queueViewCount(b) == 0, "drained end retained terminal state")
	requireThat(t, views(h) == 0, "an ended view stays registered")
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v2", "cols": 80, "rows": 24})
	fn.await(t, 4)
	told(a)
	h.fullsOffline("m1")
	m := awaitTold(t, a, 1)[0]
	requireThat(t, m["type"] == "herdr_end" && m["code"] == "offline", "told %v", m)
	requireThat(t, views(h) == 0, "a view stays on an offline machine")
}
func TestHerdrViewKeepaliveNamesTheViewsItHas(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a := termClient(h, roleFull)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 80, "rows": 24})
	fn.await(t, 1)
	id := nodeID(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	old := keepaliveEvery
	keepaliveEvery = 20 * time.Millisecond
	defer func() { keepaliveEvery = old }()
	go h.fullKeepalive(ctx)
	log := fn.await(t, 2)
	requireThat(t, log[1] == fmt.Sprintf(`herdr.client.keepalive {"client_ids":[%q]}`, id), "node log = %q", log)
}
func TestHerdrViewEndsWithItsNodesConnection(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a := termClient(h, roleFull)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 80, "rows": 24})
	fn.await(t, 1)
	told(a)
	h.connectionEnded(h.reg().MachineByID("m1"), "电脑离线") // what the hub does when a node's connection is gone
	m := awaitTold(t, a, 1)[0]
	requireThat(t, m["type"] == "herdr_end" && m["code"] == "offline", "told %v", m)
	requireThat(t, views(h) == 0, "a view stays on a machine whose connection ended")
}
func TestHerdrFocusIsForTheViewsOwnerOnAFullDevice(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a, b := termClient(h, roleFull), termClient(h, roleFull)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "v1", "cols": 100, "rows": 30})
	fn.await(t, 1)
	id := nodeID(t, h)
	say(h, b, map[string]any{"type": "herdr_focus", "id": "v1", "session_id": "pane:w1:p2"})
	say(h, a, map[string]any{"type": "herdr_focus", "id": "v1", "session_id": ""})
	say(h, a, map[string]any{"type": "herdr_focus", "id": "v1", "session_id": strings.Repeat("s", 300)})
	say(h, a, map[string]any{"type": "herdr_focus", "id": "nope", "session_id": "pane:w1:p2"})
	fn.nothingMore(t, 1)
	say(h, a, map[string]any{"type": "herdr_focus", "id": "v1", "session_id": "pane:w1:p2"})
	log := fn.await(t, 2)
	want := fmt.Sprintf(`herdr.client.focus {"client_id":%q,"session_id":"pane:w1:p2"}`, id)
	requireThat(t, log[1] == want, "node log = %q, want %q", log[1], want)
	a.role = roleAnswer
	say(h, a, map[string]any{"type": "herdr_focus", "id": "v1", "session_id": "pane:w1:p3"})
	fn.nothingMore(t, 2)
}
func TestHerdrFocusEventsTellEachViewWhetherTheChangeIsItsOwn(t *testing.T) {
	fn := newFullNode(t, nil)
	h := fn.hub
	a, b := termClient(h, roleFull), termClient(h, roleFull)
	say(h, a, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "va", "cols": 100, "rows": 30})
	say(h, b, map[string]any{"type": "herdr_open", "machine_id": "m1", "id": "vb", "cols": 100, "rows": 30})
	fn.await(t, 2)
	awaitTold(t, a, 1) // herdr_state
	awaitTold(t, b, 1)
	h.fulls.mu.Lock()
	var idA string
	for k, r := range h.fulls.byNode {
		if r.id == "va" {
			idA = k
		}
	}
	h.fulls.mu.Unlock()
	event := func(p map[string]any) {
		raw, _ := json.Marshal(p)
		h.onHerdrFocus("m1", raw)
	}
	only := func(c *client) map[string]any {
		got := awaitTold(t, c, 1)
		requireThat(t, len(got) == 1 && got[0]["type"] == "herdr_focus", "told %v", got)
		return got[0]
	}
	event(map[string]any{"workspace_id": "w1", "tab_id": "w1:t2", "pane_id": "w1:p2", "session_id": "s1", "source": "client", "client_id": idA})
	ma, mb := only(a), only(b)
	for _, m := range []map[string]any{ma, mb} {
		requireThat(t, m["machine_id"] == "m1" && m["pane_id"] == "w1:p2" && m["tab_id"] == "w1:t2" && m["workspace_id"] == "w1" && m["session_id"] == "s1" && m["source"] == "client", "told %v", m)
	}
	requireThat(t, ma["id"] == "va" && ma["mine"] == true && mb["id"] == "vb" && mb["mine"] == false, "mine: a %v, b %v", ma, mb)
	event(map[string]any{"workspace_id": "w1", "tab_id": "w1:t1", "pane_id": "w1:p1", "source": "persona", "client_id": idA})
	ma, mb = only(a), only(b)
	requireThat(t, ma["source"] == "persona" && ma["mine"] == true && mb["source"] == "persona" && mb["mine"] == false && ma["session_id"] == nil, "echo: a %v, b %v", ma, mb)
	event(map[string]any{"workspace_id": "w1", "tab_id": "w1:t1", "pane_id": "w1:p1", "source": "whatever", "client_id": idA})
	ma, mb = only(a), only(b)
	requireThat(t, ma["source"] == "other" && ma["mine"] == false && mb["mine"] == false, "other: a %v, b %v", ma, mb)
	raw, _ := json.Marshal(map[string]any{"pane_id": "w1:p1", "source": "other"})
	h.onHerdrFocus("m9", raw)
	event(map[string]any{"workspace_id": "w1", "source": "other"})
	requireEqual(t, len(told(a)), 0, "told")
}
func BenchmarkHerdrClientData(b *testing.B) {
	c := &client{out: make(chan []byte, 1)}
	c.terminal = socketflow.NewTerminalQueue(socketflow.DefaultTerminalFrames, socketflow.DefaultTerminalBytes, nil)
	r := &fullRelay{c: c, machineID: "m1", id: "v1", nodeID: "hc_1"}
	c.terminal.Open("h\x00" + r.nodeID)
	h := withHubRoster(&Hub{logger: log.New(io.Discard, "", 0)}, map[string]*Machine{}, nil)
	h.fulls.byNode = map[string]*fullRelay{"hc_1": r}
	params := dataMsg("hc_1", base64.StdEncoding.EncodeToString(make([]byte, 4096)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		h.onHerdrClientData("m1", params)
		c.terminal.Pop()
		r.acked = r.sent // the app keeps up, so the window never closes
	}
}

type heldTerminalNode struct {
	nodeCaller
	entered, release chan struct{}
	first            atomic.Bool
	mu               sync.Mutex
	input            strings.Builder
	focus            []string
	acks             int
}

func (n *heldTerminalNode) Notify(event string, v any) error {
	p := v.(map[string]any)
	if n.first.CompareAndSwap(false, true) {
		close(n.entered)
		<-n.release
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	switch event {
	case "herdr.client.input":
		n.input.WriteString(p["data"].(string))
	case "herdr.client.focus":
		n.focus = append(n.focus, p["session_id"].(string))
	case "herdr.client.ack":
		n.acks++
	}
	return nil
}
func TestHerdrStalledPasteAndCrossViewFocus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := &heldTerminalNode{entered: make(chan struct{}), release: make(chan struct{})}
		h := &Hub{}
		m := newMachine(h, MachineConfig{ID: "m"})
		m.peer = node
		h.reg().ReplaceRosterIndex(map[string]*Machine{"m": m})
		c := &client{role: roleFull, out: make(chan []byte, 8), fullViews: make(map[string]*fullRelay)}
		h.fulls.byNode = make(map[string]*fullRelay)
		for _, id := range []string{"a", "b"} {
			r := &fullRelay{c: c, id: id, nodeID: id, machineID: "m"}
			c.fullViews[id], h.fulls.byNode[id] = r, r
		}
		chunk := strings.Repeat("paste ", 5461)
		pasted := strings.Repeat(chunk, 70)
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.herdrFocus(c, "a", "first")
			for range 70 {
				h.herdrInput(c, "a", chunk, "")
				h.herdrAck(c, "a", 0)
			}
			h.herdrFocus(c, "b", "last")
		}()
		<-node.entered
		synctest.Wait()
		close(node.release)
		<-done
		synctest.Wait()
		requireThat(t, node.input.String() == pasted && node.acks == 70, "stalled node received %d of %d paste bytes and %d acknowledgments", node.input.Len(), len(pasted), node.acks)
		requireThat(t, slices.Equal(node.focus, []string{"first", "last"}) && views(h) == 2, "focus order %v; surviving views %d", node.focus, views(h))
	})
}
func TestHerdrFullQueueEventuallyDeliversEnd(t *testing.T) {
	for _, canonical := range []bool{false, true} {
		h := &Hub{}
		c := &client{out: make(chan []byte, 1), done: t.Context().Done()}
		c.canonicalContracts.Store(canonical)
		r := &fullRelay{c: c, id: "view", nodeID: "node"}
		h.fulls.byNode = map[string]*fullRelay{"node": r}
		c.fullViews = map[string]*fullRelay{"view": r}
		c.out <- []byte("previous frame")
		h.fullAbort(r, "slow browser")
		requireEqual(t, string(<-c.out), "previous frame", "retained FIFO")
		b := receiveWithin(t, c.out, time.Second, "terminal end")
		want, err := json.Marshal(fullEndMessage("view", "slow browser", "", false))
		requireNoError(t, err)
		requireEqual(t, string(b), string(compat.ProjectJSON(want, canonical)), "end frame")
		requireThat(t, !c.dropped.Load() && views(h) == 0, "congestion closed the app or retained the view")
	}
}
