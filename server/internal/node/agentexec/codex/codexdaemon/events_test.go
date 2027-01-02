package codexdaemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexRemoteSharedNotifications(t *testing.T) {
	n := remoteTestNode(t)
	c := &Remote{pool: n, ready: true, threads: map[string]Thread{
		remoteRaw: {publicID: remoteRaw, turn: "t1", partial: "streaming", buffer: &strings.Builder{}},
	}}
	t.Cleanup(c.refreshWG.Wait)
	c.message(agentexec.CodexMessage{Method: "item/started", Params: agentexec.CodexPayload(json.RawMessage(`{"threadId":"` + remoteRaw + `","item":{"type":"plan"}}`))})
	for _, tc := range []struct {
		method, fields string
		check          func(Thread) bool
	}{
		{"thread/status/changed", `,"status":{"type":"active","activeFlags":[]}`, func(th Thread) bool { return th.status == proto.StatusWorking }},
		{"thread/status/changed", `,"status":{"type":"active","activeFlags":["waitingOnApproval"]}`, func(th Thread) bool { return th.status == proto.StatusBlocked }},
		{"thread/status/changed", `,"status":{"type":"idle"}`, func(th Thread) bool { return th.status == proto.StatusDone }},
		{"thread/status/changed", `,"status":{"type":"active","activeFlags":["waitingOnUserInput"]}`, func(th Thread) bool { return th.status == proto.StatusBlocked }},
		{"thread/name/updated", `,"threadName":"New title"`, func(th Thread) bool { return th.title == "New title" }},
		{"thread/name/updated", `,"threadName":null`, func(th Thread) bool { return th.title == "New title" }},
		{"thread/queue/changed", "", nil},
		{"item/plan/delta", `,"itemId":"plan1","delta":"Plan"`, func(th Thread) bool { return th.partial == "Plan" }},
		{"item/plan/delta", `,"itemId":"plan1","delta":" text"`, func(th Thread) bool { return th.partial == "Plan text" }},
		{"turn/plan/updated", `,"turnId":"t1","plan":[{"step":"Run tests","status":"inProgress"}]`, func(th Thread) bool {
			var row proto.Session
			th.checklist.Apply(&row, time.Time{})
			return row.Plan != nil && row.Plan.Current == "Run tests"
		}},
		{"thread/closed", "", func(th Thread) bool {
			return th.status == proto.StatusDone && th.turn == "" && th.partial == "" && th.buffer == nil
		}},
	} {
		c.message(agentexec.CodexMessage{Method: tc.method, Params: agentexec.CodexPayload(json.RawMessage(`{"threadId":"` + remoteRaw + `"` + tc.fields + `}`))})
		if got := threadOf(c, remoteRaw); tc.check != nil && !tc.check(got) {
			t.Fatalf("%s%s did not update and notify: %+v", tc.method, tc.fields, got)
		}
		select {
		case <-n.kick:
		default:
			t.Fatalf("%s did not notify", tc.method)
		}
	}
}

func TestCodexRemoteRefreshPreservesBlocked(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "shared", remoteRaw, remoteOther)
	f.Mu.Lock()
	f.Active = true // Both thread/read snapshots now report Working.
	f.Mu.Unlock()
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusBlocked, "t1"
	c.threads[remoteRaw] = th
	c.asks["request"] = &remoteAsk{thread: remoteOther, cancel: func() {}}
	c.mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{remoteRaw, remoteOther} {
		if got := threadOf(c, raw).status; got != proto.StatusBlocked {
			t.Errorf("%s: got %s, want Blocked", raw, got)
		}
	}
}

func TestCodexRemoteThreadDeltasAndWrappedItem(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw, remoteOther)
	for raw, text := range map[string]string{remoteRaw: "第一线程", remoteOther: "第二线程"} {
		f.Push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": raw, "delta": text}})
	}
	waitFor(t, "separate thread deltas", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.threads[remoteRaw].partial == "第一线程" && c.threads[remoteOther].partial == "第二线程"
	})
	f.Push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": remoteOther, "item": map[string]any{"payload": map[string]any{"type": "agentMessage", "id": "message2", "text": "第二线程完成"}}}})
	waitFor(t, "wrapped item decoded", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.threads[remoteOther].partial == "第二线程完成"
	})
	c.mu.Lock()
	first := c.threads[remoteRaw].partial
	c.mu.Unlock()
	if first != "第一线程" {
		t.Fatal("second thread overwrote first")
	}
}
