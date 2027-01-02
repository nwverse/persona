package codexdaemon

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

type capturedDelta struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
	ItemID    string `json:"item_id"`
}

func captureNodeDeltas(t *testing.T, n *Registry) (count func() int, all func() []capturedDelta, last func() capturedDelta) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	peer := rpc.New("n", n2hW)
	n.peer = peer
	n.updates = deltaSink{n}
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var deltas []capturedDelta
	hub.OnEvent = func(event string, params json.RawMessage) {
		if event != "session.delta" {
			return
		}
		var d capturedDelta
		if json.Unmarshal(params, &d) == nil {
			mu.Lock()
			deltas = append(deltas, d)
			mu.Unlock()
		}
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	count = func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(deltas)
	}
	all = func() []capturedDelta {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(deltas)
	}
	last = func() capturedDelta {
		mu.Lock()
		defer mu.Unlock()
		if len(deltas) == 0 {
			return capturedDelta{}
		}
		return deltas[len(deltas)-1]
	}
	return count, all, last
}
func TestCodexRemoteLiveClearAndInterleavedTurnItemValidation(t *testing.T) {
	n := remoteTestNode(t)
	_, _, lastDelta := captureNodeDeltas(t, n)
	c := &Remote{pool: n, ready: true, threads: map[string]Thread{
		remoteRaw: {id: remoteRaw, publicID: remoteRaw, turn: "turn-2", ended: "turn-1", files: map[string][]string{}},
	}}
	t.Cleanup(c.refreshWG.Wait)

	send := func(method string, params map[string]any) {
		t.Helper()
		params["threadId"] = remoteRaw
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		c.message(agentexec.CodexMessage{Method: method, Params: agentexec.CodexPayload(raw)})
	}

	// 1. Reasoning started after a completed commentary clears the stale commentary.
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": "Step one.",
	}})
	waitFor(t, "commentary emitted", func() bool { d := lastDelta(); return d.Text == "Step one." && d.ItemID == "m1" })
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "r1", "type": "reasoning"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" {
		t.Fatalf("reasoning item/started left stale partial: %+v", th)
	}
	waitFor(t, "reasoning item/started emitted clear", func() bool { return lastDelta().Text == "" })

	// 2. Actively streaming agentMessage (m2) must NOT be clobbered by interleaved non-message
	// item/started, item/completed, subAgentActivity, stale itemId, or stale turnId events.
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "m2", "type": "agentMessage"}})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m2", "delta": "Actively streaming"})
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-interleaved", "type": "commandExecution"}})
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "sub-1", "type": "subAgentActivity"}})
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "bg-1", "type": "commandExecution"}})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m1", "delta": "STALE_DELTA"})
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "m1", "type": "agentMessage", "text": "STALE_COMPLETED"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m-old", "type": "agentMessage"}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m-old", "type": "agentMessage", "text": "OLD_TURN"}})
	if th := threadOf(c, remoteRaw); !th.liveStreaming || th.partial != "Actively streaming" || th.liveItemID != "m2" || th.buffer == nil {
		t.Fatalf("active stream clobbered by interleaved/stale events: %+v", th)
	}

	// 3. After m2 completes, a stale-turn tool start must not clear it, while an active-turn tool
	// item/completed (with missed item/started) safely clears it.
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "commentary", "text": "Actively streaming done.",
	}})
	waitFor(t, "completed commentary emitted", func() bool { d := lastDelta(); return d.Text == "Actively streaming done." && d.ItemID == "m2" })

	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "cmd-old-turn", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "Actively streaming done." || th.liveItemID != "m2" {
		t.Fatalf("stale-turn tool start cleared active-turn commentary: %+v", th)
	}

	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-missed", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" {
		t.Fatalf("missed-start tool completion left stale partial: %+v", th)
	}
	if text, itemID := n.exec.Output().DeltaWithItem(remoteRaw); text != "" || itemID != "" {
		t.Fatalf("missed-start tool completion left stale DeltaWithItem: (%q, %q)", text, itemID)
	}
	waitFor(t, "missed-start tool completion emitted clear", func() bool { return lastDelta().Text == "" })

	// 4. Late delta for already-completed & cleared m2 must NOT resurrect m2.
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m2", "delta": "RESURRECT"})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" {
		t.Fatalf("late delta resurrected completed item m2: %+v", th)
	}

	// 5. Same-turn late tool completion for a tool started BEFORE a completed final_answer (or commentary)
	// must NOT clear that completed message.
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-before-final", "type": "commandExecution"}})
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{
		"id": "m-final", "type": "agentMessage", "phase": "final_answer", "text": "Done.",
	}})
	waitFor(t, "final_answer emitted", func() bool { d := lastDelta(); return d.Text == "Done." && d.ItemID == "m-final" })
	send("item/completed", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-before-final", "type": "commandExecution"}})
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "cmd-after-final", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "Done." || th.liveItemID != "m-final" || th.livePhase != "final_answer" {
		t.Fatalf("same-turn tool event cleared final_answer: %+v", th)
	}
	if text, itemID := n.exec.Output().DeltaWithItem(remoteRaw); text != "Done." || itemID != "m-final" {
		t.Fatalf("DeltaWithItem lost final_answer after late tool event: (%q, %q)", text, itemID)
	}

	// 6. Interleaved agentMessage delta must NOT corrupt an actively streaming plan.
	send("item/started", map[string]any{"turnId": "turn-2", "item": map[string]any{"id": "plan-1", "type": "plan"}})
	send("item/plan/delta", map[string]any{"turnId": "turn-2", "itemId": "plan-1", "delta": "Plan step"})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-2", "itemId": "m-interleaved", "delta": "WRONG"})
	if th := threadOf(c, remoteRaw); th.partial != "Plan step" || th.liveItemID != "" || th.liveKind != "plan" {
		t.Fatalf("agentMessage delta corrupted active plan stream: %+v", th)
	}
}

type deltaSink struct{ r *Registry }

func (d deltaSink) Delta(id, text, item string) {
	d.r.exec.Output().RememberDeltaWithItem(id, text, item)
	_ = d.r.peer.Notify("session.delta", capturedDelta{SessionID: id, Text: text, ItemID: item})
}
func (deltaSink) Reload(string) {}
func (deltaSink) Soon()         {}

func TestCodexRemoteCommentaryThreadState(t *testing.T) {
	n := remoteTestNode(t)
	c := &Remote{pool: n, ready: true, threads: map[string]Thread{
		remoteRaw: {id: remoteRaw, publicID: remoteRaw, files: map[string][]string{}},
	}}
	t.Cleanup(c.refreshWG.Wait)
	const commentary = "Checking the logs and running the test suite."
	send := func(method string, params map[string]any) {
		t.Helper()
		params["threadId"] = remoteRaw
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		c.message(agentexec.CodexMessage{Method: method, Params: agentexec.CodexPayload(raw)})
	}

	send("turn/started", map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m1", "type": "agentMessage"}})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-1", "itemId": "m1", "delta": "Checking the logs"})
	if th := threadOf(c, remoteRaw); !th.liveStreaming || th.partial != "Checking the logs" || th.liveItemID != "m1" {
		t.Fatalf("pre-completion state = %+v", th)
	}
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": commentary,
	}})
	if th := threadOf(c, remoteRaw); th.liveStreaming || th.partial != commentary || th.liveItemID != "m1" {
		t.Fatalf("post-completion state = %+v", th)
	}
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" || th.buffer != nil || th.liveStreaming {
		t.Fatalf("stale commentary survived commandExecution item/started: %+v", th)
	}
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{
		"id": "fc-2", "type": "fileChange", "changes": []map[string]string{{"path": "/work/a.go"}},
	}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "fc-2", "type": "fileChange"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "mcp-3", "type": "mcpToolCall"}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "mcp-3", "type": "mcpToolCall"}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "m2", "type": "agentMessage"}})
	send("item/agentMessage/delta", map[string]any{"turnId": "turn-1", "itemId": "m2", "delta": commentary})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "final_answer", "text": commentary,
	}})
	send("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "plan-1", "type": "plan"}})
	send("item/completed", map[string]any{"turnId": "turn-1", "item": map[string]any{"id": "plan-1", "type": "plan", "text": "Step A"}})
	send("turn/completed", map[string]any{"turn": map[string]any{"id": "turn-1", "status": "completed"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.liveItemID != "" || th.liveStreaming {
		t.Fatalf("state after turn/completed = %+v", th)
	}
}
