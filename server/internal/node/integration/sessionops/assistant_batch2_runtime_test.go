package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Batch 2 runtime-boundary assistant cases. These enter through the public manager RPC and the runtime plugin
// socket; the only paths derived here come from the isolated HOME after startNode has switched it.

type b2HubCalls struct {
	mu       sync.Mutex
	contexts int
	tools    [][]byte
	calls    [][]byte
}

func b2AssistantHub(n *testNode) *b2HubCalls {
	h := &b2HubCalls{}
	n.setOnRequest(func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch method {
		case "assistant.context":
			h.contexts++
			return map[string]any{"text": "- 现在：测试时间\n- 在线电脑：测试机"}, true, nil
		case "assistant.lark":
			return map[string]any{}, true, nil
		case "mcp.tools":
			var p struct {
				Assistant bool `json:"assistant"`
			}
			_ = json.Unmarshal(params, &p)
			tools := []proto.Tool{{Name: "phone_contacts", InputSchema: json.RawMessage(`{"type":"object"}`)}}
			if p.Assistant {
				tools = append(tools, proto.Tool{Name: "ask_user", InputSchema: json.RawMessage(`{"type":"object"}`)})
			}
			h.tools = append(h.tools, append([]byte(nil), params...))
			return map[string]any{"tools": tools}, true, nil
		case "mcp.call":
			h.calls = append(h.calls, append([]byte(nil), params...))
			return proto.TextResult("ok", false), true, nil
		}
		return nil, false, nil
	})
	return h
}

func b2StartRuntimeAssistant(t *testing.T, n *testNode, rp *runtimePlugin, sid, cwd string) string {
	t.Helper()
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{
				"session_id": sid, "cwd": cwd, "status": "idle",
			}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	rep := n.call("assistant.send", map[string]any{"launcher": "dsh", "cwd": cwd, "text": "hello"})
	if rep.result == "" {
		t.Fatalf("assistant.send: %+v", rep)
	}
	var started struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(rep.result), &started); err != nil {
		t.Fatalf("assistant.send result %q: %v", rep.result, err)
	}
	if started.SessionID != sid {
		t.Fatalf("session_id = %q, want %q", started.SessionID, sid)
	}
	return sid
}

func b2WaitSessionIdle(n *testNode, sid string) {
	n.untilRow("idle session "+sid, sid, func(s proto.Session) bool {
		return s.SessionID == sid && s.Status == proto.StatusIdle
	})
}

func TestResumeOnlyStillReportsGoneForTrulyMissingSessions(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	for _, sid := range []string{"missing", "11111111-2222-3333-4444-555555555555"} {
		rep := n.call("assistant.send", map[string]any{
			"session_id":  sid,
			"text":        "hello",
			"resume_only": true,
		})
		if rep.result != "" || !strings.Contains(rep.message, "is gone") {
			t.Fatalf("sid=%s: reply=%+v, want an is-gone error", sid, rep)
		}
	}
}

func TestRuntimeAssistantModeForwardsAssistant(t *testing.T) {
	n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
	b2AssistantHub(n)
	cwd := runtimeHomeDir()
	const sid = "session-a1"
	b2StartRuntimeAssistant(t, n, rp, sid, cwd)

	if rep := n.call("session.modes", map[string]any{"session_id": sid, "permission_mode": "plan"}); rep.result == "" {
		t.Fatalf("session.modes: %+v", rep)
	}
	calls := rp.conn.asked("session.modes")
	if len(calls) != 1 {
		t.Fatalf("session.modes calls: %s", calls)
	}
	var got struct {
		SessionID string `json:"session_id"`
		Mode      string `json:"permission_mode"`
		Assistant bool   `json:"assistant"`
	}
	if err := json.Unmarshal([]byte(calls[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got.SessionID != sid || got.Mode != "plan" || !got.Assistant {
		t.Fatalf("session.modes payload: %s", calls[0])
	}
}

func TestAssistantPublicSendOnRuntimeSkipsSnapshot(t *testing.T) {
	n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
	hub := b2AssistantHub(n)
	cwd := runtimeHomeDir()
	const sid = "session-a1"
	b2StartRuntimeAssistant(t, n, rp, sid, cwd)

	hub.mu.Lock()
	hub.contexts = 0
	hub.mu.Unlock()
	if rep := n.call("session.send", map[string]any{"session_id": sid, "text": "public mention", "public": true}); rep.result == "" {
		t.Fatalf("public session.send: %+v", rep)
	}
	hub.mu.Lock()
	contextCalls := hub.contexts
	hub.mu.Unlock()
	if contextCalls != 0 {
		t.Fatalf("public runtime send requested %d owner snapshots", contextCalls)
	}
	sends := rp.conn.asked("session.send")
	if len(sends) != 2 || strings.Contains(sends[1], "测试时间") {
		t.Fatalf("public runtime input carries the owner snapshot: %s", sends)
	}
}

func TestAssistantToolsOnlyForTheAssistantsConversations(t *testing.T) {
	n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
	calls := b2AssistantHub(n)
	plain := n.connect(plugin{id: "other", agent: "other", caps: map[string]bool{"send": true}})
	cwd := runtimeHomeDir()
	const sid = "session-a1"
	b2StartRuntimeAssistant(t, n, rp, sid, cwd)
	rp.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": sid, "cwd": cwd, "status": "idle"},
		{"session_id": "session-w", "cwd": "/w/app", "status": "idle"},
	}})
	n.untilRow("listed session-w", "session-w", func(s proto.Session) bool { return s.SessionID == "session-w" })

	toolNames := func(c *pluginConn, assistant bool) []string {
		var res struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err := c.peer.Call(n.ctx, "mcp.tools", map[string]any{"assistant": assistant}, &res); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, tool := range res.Tools {
			out = append(out, tool.Name)
		}
		return out
	}
	if got := toolNames(plain, true); strings.Contains(strings.Join(got, ","), "ask_user") {
		t.Fatalf("a runtime that does not run the assistant got %v", got)
	}
	if got := strings.Join(toolNames(rp.conn, true), ","); !strings.Contains(got, "ask_user") {
		t.Fatalf("the assistant's runtime got %v", got)
	}

	callTool := func(c *pluginConn, session string) map[string]any {
		var res proto.ToolResult
		if err := c.peer.Call(n.ctx, "mcp.call", map[string]any{
			"name": "ask_user", "args": map[string]any{}, "session_id": session, "assistant": true,
		}, &res); err != nil {
			t.Fatal(err)
		}
		calls.mu.Lock()
		defer calls.mu.Unlock()
		var p map[string]any
		_ = json.Unmarshal(calls.calls[len(calls.calls)-1], &p)
		return p
	}
	if p := callTool(rp.conn, sid); p["assistant"] != true || p["session_id"] != sid {
		t.Fatalf("the assistant's call %v", p)
	}
	if p := callTool(rp.conn, "session-w"); p["assistant"] == true {
		t.Fatalf("a call from another conversation passed as the assistant's: %v", p)
	}
	if p := callTool(plain, sid); p["assistant"] == true {
		t.Fatalf("another runtime's call passed as the assistant's: %v", p)
	}
}

func TestRuntimeAgentToolsRequireOwnedSessions(t *testing.T) {
	n, host := assistantRuntime(t, "dsh", "dsh", nil, nil)
	calls := b2AssistantHub(n)
	other := n.connect(plugin{id: "other", agent: "other", caps: map[string]bool{"send": true}})
	const sid = "session-leader"
	host.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": sid, "cwd": "/w/app", "status": "idle"},
	}})
	n.untilRow("listed "+sid, sid, func(s proto.Session) bool { return s.SessionID == sid })

	ctx := context.Background()
	for _, runtime := range []*pluginConn{host.conn, other} {
		var result struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err := runtime.peer.Call(ctx, "mcp.tools", map[string]any{"leader_only": true, "session_id": sid}, &result); err != nil {
			t.Fatal(err)
		}
		if (len(result.Tools) > 0) != (runtime == host.conn) {
			t.Fatalf("unexpected discovery result: %+v", result)
		}
		for _, name := range []string{"task_plan", "report_to_supervisor"} {
			var res proto.ToolResult
			if err := runtime.peer.Call(ctx, "mcp.call", map[string]any{"name": name, "session_id": sid}, &res); err != nil {
				t.Fatal(err)
			}
			if res.IsError != (runtime == other) {
				t.Fatalf("%s: unexpected call result: %+v", name, res)
			}
		}
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	if len(calls.tools) != 1 || len(calls.calls) != 2 {
		t.Fatalf("unexpected manager requests: tools %s, calls %s", calls.tools, calls.calls)
	}
	for _, raw := range append(append([][]byte(nil), calls.tools...), calls.calls...) {
		var req struct {
			SessionID string `json:"session_id"`
			Assistant bool   `json:"assistant"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.SessionID != sid || req.Assistant {
			t.Fatalf("unexpected caller: %s (%v)", raw, err)
		}
	}
}

func TestAssistantRuntimeStartPropagatesPermissionMode(t *testing.T) {
	n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
	b2AssistantHub(n)
	cwd := t.TempDir()
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{
				"session_id": "session-perm-1", "cwd": cwd, "status": "idle",
			}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	if rep := n.call("assistant.send", map[string]any{
		"cwd":             cwd,
		"launcher":        "dsh",
		"text":            "hello",
		"permission_mode": "acceptEdits",
	}); rep.result == "" {
		t.Fatalf("assistant.send: %+v", rep)
	}
	starts := rp.conn.asked("session.start")
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	var start struct {
		PermissionMode string `json:"permission_mode"`
	}
	if err := json.Unmarshal([]byte(starts[0]), &start); err != nil {
		t.Fatal(err)
	}
	if start.PermissionMode != "acceptEdits" {
		t.Fatalf("session.start permission_mode = %q, want acceptEdits (%s)", start.PermissionMode, starts[0])
	}
}

type b2RotationRuntime struct {
	t         *testing.T
	n         *testNode
	conn      *pluginConn
	dir       string
	mu        sync.Mutex
	recovery  []string
	resetNext bool
}

func b2NewRotationRuntime(t *testing.T, rotating bool) *b2RotationRuntime {
	t.Helper()
	caps := map[string]bool{"supervision_policy": true}
	if rotating {
		caps["supervision_policy_rotates"] = true
	}
	n, rp := assistantRuntime(t, "opencode", "opencode", caps, nil)
	r := &b2RotationRuntime{t: t, n: n, conn: rp.conn, dir: runtimeHomeDir()}
	n.setOnRequest(func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		if method == "assistant.context" {
			var p struct {
				RecoveryID string `json:"recovery_id"`
			}
			_ = json.Unmarshal(params, &p)
			r.mu.Lock()
			r.recovery = append(r.recovery, p.RecoveryID)
			r.mu.Unlock()
			answer := map[string]any{"text": "CONTEXT_BLOCK"}
			if p.RecoveryID != "" {
				answer["recovery_id"], answer["recovery"] = p.RecoveryID, "RECOVERY_BLOCK"
			}
			return answer, true, nil
		}
		if method == "assistant.lark" {
			return map[string]any{}, true, nil
		}
		if method == "mcp.tools" {
			return map[string]any{"tools": []any{}}, true, nil
		}
		return nil, false, nil
	})
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": map[string]any{
				"session_id": rotationSessionID, "cwd": r.dir, "status": "idle",
			}}, nil
		case "session.send":
			r.mu.Lock()
			reset := r.resetNext
			r.resetNext = false
			r.mu.Unlock()
			if reset {
				return map[string]any{"context_reset": true}, nil
			}
			return map[string]any{}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	return r
}

const rotationSessionID = "ses_rotation000000000000000000"

func (r *b2RotationRuntime) send(text, policy, style string) {
	r.t.Helper()
	p := map[string]any{"launcher": "opencode", "cwd": r.dir, "text": text,
		"supervision_instructions": policy, "style_instructions": style}
	if _, ok := savedRecord(r.n, rotationSessionID); ok {
		p["session_id"] = rotationSessionID
	}
	if rep := r.n.call("assistant.send", p); rep.result == "" {
		r.t.Fatalf("assistant.send: %+v", rep)
	}
	r.idle()
}

func (r *b2RotationRuntime) idle() {
	r.t.Helper()
	r.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": rotationSessionID, "cwd": r.dir, "status": proto.StatusIdle},
	}})
	b2WaitSessionIdle(r.n, rotationSessionID)
}

func (r *b2RotationRuntime) lastField(field string) string {
	r.t.Helper()
	sends := r.conn.asked("session.send")
	if len(sends) == 0 {
		r.t.Fatal("no session.send")
	}
	var p map[string]json.RawMessage
	if err := json.Unmarshal([]byte(sends[len(sends)-1]), &p); err != nil {
		r.t.Fatal(err)
	}
	var value string
	_ = json.Unmarshal(p[field], &value)
	return value
}

func (r *b2RotationRuntime) lastContext() string {
	r.t.Helper()
	sends := r.conn.asked("session.send")
	if len(sends) == 0 {
		r.t.Fatal("no session.send")
	}
	var p struct {
		Context string `json:"context"`
	}
	if err := json.Unmarshal([]byte(sends[len(sends)-1]), &p); err != nil {
		r.t.Fatal(err)
	}
	return p.Context
}

func (r *b2RotationRuntime) recoveryPending() bool {
	row, ok := savedRecord(r.n, rotationSessionID)
	return ok && row.RecoveryPending != ""
}

func (r *b2RotationRuntime) compact() {
	r.t.Helper()
	if rep := r.n.call("assistant.compact", map[string]any{"session_id": rotationSessionID}); rep.result == "" {
		r.t.Fatalf("assistant.compact: %+v", rep)
	}
	for i, status := range []string{proto.StatusWorking, proto.StatusDone} {
		r.conn.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{{
			SessionID: rotationSessionID, Cwd: r.dir, Status: status, Rev: int64(i + 1),
		}}})
	}
	r.n.until("compaction to settle", func() bool {
		c := listRows(r.n)[rotationSessionID].Compaction
		return c != nil && c.State == proto.CompactionDone
	})
}

func TestRotatingRuntimeKeepsFrozenOpeningUntilCompaction(t *testing.T) {
	for _, rotating := range []bool{true, false} {
		name := "rotating"
		if !rotating {
			name = "keeps session"
		}
		t.Run(name, func(t *testing.T) {
			r := b2NewRotationRuntime(t, rotating)
			r.send("first", "POLICY_A", "")
			frozen := r.lastField("supervision_instructions")
			if frozen == "" || len(r.conn.asked("session.start")) != 1 {
				t.Fatalf("first input: layer=%q starts=%d", frozen, len(r.conn.asked("session.start")))
			}
			for _, step := range []struct{ name, policy, style string }{
				{"changed policy", "POLICY_B", ""},
				{"changed style card", "POLICY_B", "CARD_A"},
				{"demotion", "", ""},
			} {
				r.send(step.name, step.policy, step.style)
				if got := r.lastField("supervision_instructions"); got != frozen {
					t.Fatalf("%s: plugin got %q, want creation layer", step.name, got)
				}
				if strings.Contains(r.lastContext(), "RECOVERY_BLOCK") || r.recoveryPending() || len(r.conn.asked("session.start")) != 1 {
					t.Fatalf("%s: must keep the session and carry no recovery", step.name)
				}
			}
			if !rotating {
				return
			}
			r.compact()
			r.send("after compaction", "POLICY_B", "CARD_A")
			if got := r.lastField("supervision_instructions"); !strings.Contains(got, "POLICY_B") || !strings.Contains(got, "CARD_A") {
				t.Fatalf("first input after compaction must carry the new opening, got %q", got)
			}
			if got := r.lastContext(); strings.Count(got, "RECOVERY_BLOCK") != 1 || r.recoveryPending() {
				t.Fatalf("recovery must ride the first post-compaction input once and be consumed, got %q pending=%v", got, r.recoveryPending())
			}
			r.send("after compaction again", "POLICY_B", "CARD_A")
			if strings.Contains(r.lastContext(), "RECOVERY_BLOCK") {
				t.Fatal("the recovery goes with one input only")
			}
		})
	}
}

func TestUnexpectedContextResetResendsEverythingNext(t *testing.T) {
	r := b2NewRotationRuntime(t, true)
	r.send("first", "POLICY_A", "")
	r.mu.Lock()
	r.resetNext = true
	r.mu.Unlock()
	r.send("same policy, but the runtime started a new session", "POLICY_A", "")
	if !r.recoveryPending() {
		t.Fatal("context_reset the node did not expect must leave a recovery pending")
	}
	r.send("next", "POLICY_A", "")
	if !strings.Contains(r.lastContext(), "RECOVERY_BLOCK") {
		t.Fatalf("the input after an unexpected reset must carry the recovery, got %q", r.lastContext())
	}
}

var b2ViewErrorsAnswer = map[string]any{
	"text":                "- 现在：测试时间",
	"view_errors":         "<persona-view-errors>\nexample problem\n</persona-view-errors>",
	"view_error_receipts": []map[string]any{{"item_id": "item-1", "digest": "d1"}},
}

func TestViewErrorsGoWithARuntimeMessageAndAreAckedAfterIt(t *testing.T) {
	n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
	var mu sync.Mutex
	var acks []string
	n.setOnRequest(func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		if method != "assistant.context" {
			return nil, false, nil
		}
		var p struct {
			Ack json.RawMessage `json:"ack"`
		}
		_ = json.Unmarshal(params, &p)
		if len(p.Ack) > 0 {
			mu.Lock()
			acks = append(acks, string(p.Ack))
			mu.Unlock()
			return map[string]any{}, true, nil
		}
		return b2ViewErrorsAnswer, true, nil
	})
	const sid = "session-a1"
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": sid, "cwd": runtimeHomeDir(), "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	cwd := runtimeHomeDir()
	if rep := n.call("assistant.send", map[string]any{"launcher": "dsh", "cwd": cwd, "text": "hello"}); rep.result == "" {
		t.Fatalf("assistant.send: %+v", rep)
	}
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(acks)
	}
	n.until("the first ack", func() bool { return count() == 1 })
	sends := rp.conn.asked("session.send")
	if len(sends) == 0 {
		t.Fatal("no session.send")
	}
	var p struct {
		Context string `json:"context"`
	}
	if err := json.Unmarshal([]byte(sends[0]), &p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Context, "测试时间") || !strings.HasSuffix(p.Context, "</persona-view-errors>") {
		t.Fatalf("context %q", p.Context)
	}

	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			return nil, errors.New("busy")
		}
		return map[string]any{"ok": true}, nil
	})
	if rep := n.call("assistant.send", map[string]any{"session_id": sid, "text": "next"}); rep.result != "" {
		t.Fatalf("a refused send answered ok: %+v", rep)
	}
	time.Sleep(50 * time.Millisecond) // sleep-ok: confirm refused send emits no async view-error ack
	if count() != 1 {
		t.Fatal("view errors acked for a message the runtime refused")
	}
}

func TestAssistantOnAgyKeepsWorkflowCommandFirstAndContextLast(t *testing.T) {
	n, rp := assistantRuntime(t, "agy", "agy", nil, nil)
	b2AssistantHub(n)
	cwd := runtimeHomeDir()
	const sid = "agy-a1"
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": sid, "cwd": cwd, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	if rep := n.call("assistant.send", map[string]any{"launcher": "agy", "cwd": cwd, "text": "warm up"}); rep.result == "" {
		t.Fatalf("warm up assistant.send: %+v", rep)
	}
	send := func(text string) (sent struct {
		Text    string `json:"text"`
		Context string `json:"context"`
	}) {
		t.Helper()
		rep := n.call("session.send", map[string]any{
			"session_id": sid, "text": text, "origin_known": true,
		})
		if rep.result == "" {
			t.Fatalf("session.send: %+v", rep)
		}
		all := rp.conn.asked("session.send")
		if err := json.Unmarshal([]byte(all[len(all)-1]), &sent); err != nil {
			t.Fatal(err)
		}
		return sent
	}
	if got := send(" \t/boost fix the race\nkeep the body"); got.Text != "/boost fix the race\nkeep the body" ||
		!strings.Contains(got.Context, "测试时间") {
		t.Fatalf("workflow prompt = %+v", got)
	}
	if got := send("/status"); got.Text != "/status" || got.Context != "" {
		t.Fatalf("/status prompt = %+v", got)
	}
	if got := send("/tmp/report.md"); got.Text != "/tmp/report.md" || !strings.Contains(got.Context, "测试时间") {
		t.Fatalf("path prompt = %+v", got)
	}
}
