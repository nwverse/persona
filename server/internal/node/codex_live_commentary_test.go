//go:build !node_shard || node_codex

package node

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func TestCodexRemoteCommentaryClearedOnToolStartAndAllowsIdenticalFollowUp(t *testing.T) {
	n := remoteTestNode(t)
	fh := withFakeHub(t, n)
	home := t.TempDir()
	writeRollout(t, home, remoteRaw, t.TempDir(), time.Now(), time.Now(),
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"`+remoteRaw+`","cwd":"/work"}}`,
		event("task_started"),
	)
	rollout := rolloutPath(home, remoteRaw)
	publicID := n.registerCodex(home, remoteRaw, rollout)
	c := &codexRemote{n: n, ready: true, threads: map[string]remoteThread{
		remoteRaw: {id: remoteRaw, publicID: publicID, files: map[string][]string{}},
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
	deltaCount := func() int {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		return len(fh.deltas)
	}
	lastDelta := func() string {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		if len(fh.deltas) == 0 {
			return ""
		}
		return fh.deltas[len(fh.deltas)-1]
	}

	const commentary = "Checking the logs and running the test suite."
	send("turn/started", map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}})
	send("item/started", map[string]any{"item": map[string]any{"id": "m1", "type": "agentMessage"}})
	send("item/agentMessage/delta", map[string]any{"itemId": "m1", "delta": commentary})
	send("item/completed", map[string]any{"item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": commentary,
	}})

	if got := threadOf(c, remoteRaw).partial; got != commentary {
		t.Fatalf("partial after commentary item/completed = %q, want %q", got, commentary)
	}
	if got := n.execution().Output().Delta(publicID); got != commentary {
		t.Fatalf("RememberDelta after commentary item/completed = %q, want %q", got, commentary)
	}
	waitFor(t, "commentary delta sent", func() bool { return lastDelta() == commentary })

	beforeTool := deltaCount()
	// Tool #1 starts: stale commentary must be cleared from t.partial, Output.RememberDelta, and hub subscribers.
	send("item/started", map[string]any{"item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "" || th.buffer != nil {
		t.Fatalf("stale partial survived commandExecution item/started: partial=%q buffer=%v", th.partial, th.buffer)
	}
	if got := n.execution().Output().Delta(publicID); got != "" {
		t.Fatalf("RememberDelta still holds commentary after tool start: %q", got)
	}
	waitFor(t, "empty delta clears live slot on tool start", func() bool {
		return deltaCount() > beforeTool && lastDelta() == ""
	})

	afterClear := deltaCount()
	// Consecutive tool calls (#1 complete, #2 fileChange, #3 mcpToolCall) keep live text empty without re-emitting.
	send("item/completed", map[string]any{"item": map[string]any{"id": "cmd-1", "type": "commandExecution"}})
	send("item/started", map[string]any{"item": map[string]any{
		"id": "fc-2", "type": "fileChange", "changes": []map[string]string{{"path": "/work/a.go"}},
	}})
	send("item/completed", map[string]any{"item": map[string]any{"id": "fc-2", "type": "fileChange"}})
	send("item/started", map[string]any{"item": map[string]any{"id": "mcp-3", "type": "mcpToolCall"}})
	send("item/completed", map[string]any{"item": map[string]any{"id": "mcp-3", "type": "mcpToolCall"}})

	if got := threadOf(c, remoteRaw).partial; got != "" {
		t.Fatalf("partial non-empty during multi-tool sequence: %q", got)
	}
	if got := n.execution().Output().Delta(publicID); got != "" {
		t.Fatalf("RememberDelta non-empty during multi-tool sequence: %q", got)
	}

	// A new subscriber watching the running session must not receive the stale commentary replay.
	if err := n.watch(publicID, 0); err != nil {
		t.Fatalf("watch: %v", err)
	}
	t.Cleanup(func() { n.unwatch(publicID) })

	// A genuinely new agentMessage after the tools with the exact same text must still stream normally.
	// Flush the RPC pipe via item/started (which emits "") and verify no stale commentary preceded it.
	send("item/started", map[string]any{"item": map[string]any{"id": "m2", "type": "agentMessage"}})
	waitFor(t, "follow-up item/started flushed pipe", func() bool { return deltaCount() > afterClear })
	fh.mu.Lock()
	between := append([]string(nil), fh.deltas[afterClear:]...)
	fh.mu.Unlock()
	if len(between) != 1 || between[0] != "" {
		t.Fatalf("unexpected delta(s) emitted during multi-tool run / new watch: %q, want single empty clear from m2 start", between)
	}

	beforeFollowUp := deltaCount()
	send("item/agentMessage/delta", map[string]any{"itemId": "m2", "delta": commentary})
	send("item/completed", map[string]any{"item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "final_answer", "text": commentary,
	}})
	if got := threadOf(c, remoteRaw).partial; got != commentary {
		t.Fatalf("partial after identical follow-up message = %q, want %q", got, commentary)
	}
	if got := n.execution().Output().Delta(publicID); got != commentary {
		t.Fatalf("RememberDelta after identical follow-up message = %q, want %q", got, commentary)
	}
	waitFor(t, "identical follow-up delta emitted", func() bool {
		return deltaCount() > beforeFollowUp && lastDelta() == commentary
	})

	beforeDone := deltaCount()
	send("turn/completed", map[string]any{"turn": map[string]any{"id": "turn-1", "status": "completed"}})
	if got := threadOf(c, remoteRaw).partial; got != "" {
		t.Fatalf("partial after turn/completed = %q, want empty", got)
	}
	waitFor(t, "turn/completed clears final live delta", func() bool {
		return deltaCount() > beforeDone && lastDelta() == ""
	})
}

func TestCodexRemoteLiveClearEdgeCases(t *testing.T) {
	n := remoteTestNode(t)
	fh := withFakeHub(t, n)
	c := &codexRemote{n: n, ready: true, threads: map[string]remoteThread{
		remoteRaw: {id: remoteRaw, publicID: remoteRaw, files: map[string][]string{}},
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
	lastDelta := func() string {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		if len(fh.deltas) == 0 {
			return ""
		}
		return fh.deltas[len(fh.deltas)-1]
	}

	// 1. Reasoning started after a completed commentary clears the stale commentary.
	send("item/completed", map[string]any{"item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": "Step one.",
	}})
	waitFor(t, "commentary emitted", func() bool { return lastDelta() == "Step one." })
	send("item/started", map[string]any{"item": map[string]any{"id": "r1", "type": "reasoning"}})
	if got := threadOf(c, remoteRaw).partial; got != "" {
		t.Fatalf("reasoning item/started left stale partial: %q", got)
	}
	if got := n.execution().Output().Delta(remoteRaw); got != "" {
		t.Fatalf("reasoning item/started left stale RememberDelta: %q", got)
	}
	waitFor(t, "reasoning item/started emitted clear", func() bool { return lastDelta() == "" })

	// 2. subAgentActivity and non-text item/completed must NOT clobber an actively streaming agentMessage.
	send("item/started", map[string]any{"item": map[string]any{"id": "m2", "type": "agentMessage"}})
	send("item/agentMessage/delta", map[string]any{"itemId": "m2", "delta": "Actively streaming"})
	send("item/started", map[string]any{"item": map[string]any{"id": "sub-1", "type": "subAgentActivity"}})
	send("item/completed", map[string]any{"item": map[string]any{"id": "bg-1", "type": "commandExecution"}})
	if th := threadOf(c, remoteRaw); th.partial != "Actively streaming" || th.buffer == nil {
		t.Fatalf("active stream clobbered: partial=%q buffer=%v", th.partial, th.buffer)
	}

	// 3. A completed commentary (buffer == nil) is also cleared if a tool's item/completed arrives without item/started.
	send("item/completed", map[string]any{"item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "commentary", "text": "Actively streaming done.",
	}})
	waitFor(t, "completed commentary emitted", func() bool { return lastDelta() == "Actively streaming done." })
	send("item/completed", map[string]any{"item": map[string]any{"id": "cmd-missed", "type": "commandExecution"}})
	if got := threadOf(c, remoteRaw).partial; got != "" {
		t.Fatalf("missed-start tool completion left stale partial: %q", got)
	}
	if got := n.execution().Output().Delta(remoteRaw); got != "" {
		t.Fatalf("missed-start tool completion left stale RememberDelta: %q", got)
	}
	waitFor(t, "missed-start tool completion emitted clear", func() bool { return lastDelta() == "" })
}

func TestCodexAssistantCommentaryClearedOnToolStartAndAllowsIdenticalFollowUp(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	cwd := t.TempDir()
	p, _, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{Thread: testThread, Turn: "turn-1"}, func(s *procNow) { s.ID = testThread })

	deltaCount := func() int {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		return len(fh.deltas)
	}
	lastDelta := func() string {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		if len(fh.deltas) == 0 {
			return ""
		}
		return fh.deltas[len(fh.deltas)-1]
	}

	const commentary = "Checking assistant logs before running commands."
	f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1"}}})
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "item": map[string]any{"id": "m1", "type": "agentMessage"}}})
	f.push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": testThread, "itemId": "m1", "delta": commentary}})
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "item": map[string]any{
		"id": "m1", "type": "agentMessage", "phase": "commentary", "text": commentary,
	}}})
	waitFor(t, "assistant commentary delta", func() bool {
		return n.execution().Output().Delta(p.ID()) == commentary && lastDelta() == commentary
	})

	beforeTool := deltaCount()
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "item": map[string]any{"id": "cmd-1", "type": "commandExecution"}}})
	waitFor(t, "assistant commentary cleared on tool start", func() bool {
		return n.execution().Output().Delta(p.ID()) == "" && deltaCount() > beforeTool && lastDelta() == ""
	})

	// Non-delta commentary item/completed followed by a tool call must also clear cleanly.
	const shortNote = "Running next check."
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "item": map[string]any{
		"id": "m2", "type": "agentMessage", "phase": "commentary", "text": shortNote,
	}}})
	waitFor(t, "non-delta commentary emitted", func() bool {
		return n.execution().Output().Delta(p.ID()) == shortNote && lastDelta() == shortNote
	})
	beforeSecondTool := deltaCount()
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "item": map[string]any{
		"id": "fc-2", "type": "fileChange", "changes": []map[string]string{{"path": cwd + "/a.go"}},
	}}})
	waitFor(t, "non-delta commentary cleared on fileChange start", func() bool {
		return n.execution().Output().Delta(p.ID()) == "" && deltaCount() > beforeSecondTool && lastDelta() == ""
	})

	// A genuinely new follow-up message with identical text streams normally.
	beforeFollowUp := deltaCount()
	f.push(map[string]any{"method": "item/started", "params": map[string]any{"threadId": testThread, "item": map[string]any{"id": "m3", "type": "agentMessage"}}})
	f.push(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": testThread, "itemId": "m3", "delta": commentary}})
	f.push(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": testThread, "item": map[string]any{
		"id": "m3", "type": "agentMessage", "phase": "final_answer", "text": commentary,
	}}})
	waitFor(t, "identical follow-up emitted", func() bool {
		return n.execution().Output().Delta(p.ID()) == commentary && deltaCount() > beforeFollowUp && strings.TrimSpace(lastDelta()) == commentary
	})
}
