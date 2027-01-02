package sessionops_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Runtime-plugin assistant cases moved from the node root: they enter through the public runtime socket
// (n.connect) and the manager RPC (assistant.send / assistant.warm / assistant.permissions.reset), with no
// access to root-package process/record fields.

type runtimePlugin struct {
	conn *pluginConn
	mu   sync.Mutex
	// answer may be replaced between messages; the plugin closure reads it under the lock.
	answer func(method string, params json.RawMessage) (any, error)
}

func (rp *runtimePlugin) setAnswer(fn func(method string, params json.RawMessage) (any, error)) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	rp.answer = fn
}

func (rp *runtimePlugin) currentAnswer() func(method string, params json.RawMessage) (any, error) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	return rp.answer
}

func assistantRuntime(t *testing.T, launcher, agent string, caps map[string]bool, answer func(method string, params json.RawMessage) (any, error)) (*testNode, *runtimePlugin) {
	t.Helper()
	// startNode switches HOME to a throw-away directory; every path used below must be derived after it returns.
	n := startNode(t, nil)
	n.configure()
	rp := &runtimePlugin{}
	// Initialise the answer before the plugin connection starts serving requests.
	rp.answer = answer
	merged := map[string]bool{"start": true, "send": true, "interrupt": true, "assistant": true}
	for k, v := range caps {
		merged[k] = v
	}
	rp.conn = n.connect(plugin{
		id: launcher, agent: agent, caps: merged,
		answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
			if fn := rp.currentAnswer(); fn != nil {
				return fn(method, params)
			}
			return map[string]any{"ok": true}, nil
		},
	})
	return n, rp
}

func runtimeHomeDir() string {
	return filepath.Join(os.Getenv("HOME"), ".persona", "assistant")
}

func listedSessions(t *testing.T, n *testNode) map[string]proto.Session {
	t.Helper()
	return listRows(n)
}

func TestResetAssistantPermissionsRuntimeNeedsRestart(t *testing.T) {
	const sid = "session-a1"
	n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
	// Derive cwd only after startNode isolated HOME.
	dir := runtimeHomeDir()
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": sid, "cwd": dir, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	rep := n.call("assistant.send", map[string]any{"launcher": "dsh", "cwd": dir, "text": "hello"})
	if rep.result == "" {
		t.Fatalf("assistant.send failed: %+v", rep)
	}
	reset := n.call("assistant.permissions.reset", map[string]any{"session_id": sid})
	if reset.result == "" || !strings.Contains(reset.result, `"restart_required":true`) {
		t.Fatalf("runtime reset must disclose the limitation: %+v", reset)
	}
	if len(rp.conn.asked("session.close")) != 0 || len(rp.conn.asked("session.interrupt")) != 0 {
		t.Fatal("runtime interrupted or destroyed instead of reporting the unsupported reset")
	}
}

func TestResetAssistantPermissionsRejectsTerminal(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	if rep := n.call("assistant.permissions.reset", map[string]any{"session_id": "88888888-8888-4888-8888-888888888888"}); rep.result != "" {
		t.Fatalf("reset accepted a conversation the node does not own: %+v", rep)
	}
}

func TestClaudeRuntimeResumeDefaultOnlyWhenStopped(t *testing.T) {
	const id = "session-claude-default"
	n, rp := assistantRuntime(t, "custom-claude-runtime", "claude", map[string]bool{"modes": true}, nil)
	// Derive cwd only after startNode isolated HOME.
	cwd := runtimeHomeDir()
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{
				"session_id": id, "cwd": cwd, "status": "idle", "agent": "claude",
				"capabilities": map[string]any{"permission_modes": []string{proto.ModeDefault, proto.ModePlan}},
			}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	if rep := n.call("assistant.send", map[string]any{
		"cwd": cwd, "launcher": "custom-claude-runtime", "text": "first",
		"permission_mode": proto.ModeDefault, "default_permission_mode": proto.ModeDefault,
	}); rep.result == "" {
		t.Fatalf("first send: %+v", rep)
	}
	if rep := n.call("assistant.send", map[string]any{
		"session_id": id, "text": "keep the live mode", "default_permission_mode": proto.ModePlan,
	}); rep.result == "" {
		t.Fatalf("live send: %+v", rep)
	}
	rp.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": id, "cwd": cwd, "status": "offline", "agent": "claude",
		"capabilities": map[string]any{"permission_modes": []string{proto.ModeDefault, proto.ModePlan}},
	}}})
	n.untilRow("stopped Claude runtime session", id, func(s proto.Session) bool { return s.Status == proto.StatusOffline })
	if rep := n.call("assistant.send", map[string]any{
		"session_id": id, "text": "resume with the current default", "default_permission_mode": proto.ModePlan,
	}); rep.result == "" {
		t.Fatalf("resume send: %+v", rep)
	}

	sends := rp.conn.asked("session.send")
	if len(sends) != 3 {
		t.Fatalf("runtime sends: %s", sends)
	}
	for i, want := range []string{proto.ModeDefault, proto.ModeDefault, proto.ModePlan} {
		var sent struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal([]byte(sends[i]), &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Mode != want {
			t.Fatalf("send %d mode = %q, want %q; send=%s", i+1, sent.Mode, want, sends[i])
		}
	}
}

func TestClaudeRuntimeUUIDLiveSendKeepsMode(t *testing.T) {
	const id = "dddddddd-0000-4000-8000-0000000000aa"
	cwd := t.TempDir()
	// startNode switches HOME to a throw-away directory; create the transcript only after it returns so it never
	// touches the host's real ~/.claude/projects tree.
	n, rp := assistantRuntime(t, "custom-claude-uuid", "claude", nil, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": id, "cwd": cwd, "status": "idle", "agent": "claude"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	dir := filepath.Join(os.Getenv("HOME"), ".claude", "projects", "-w-app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := `{"type":"user","uuid":"u1","timestamp":"2026-11-04T10:00:00Z","cwd":"/w/app","message":{"role":"user","content":"fix the build"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T10:00:05Z","message":{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"existing transcript"}]}}` + "\n" +
		strings.Repeat(" ", 4096) + "\n"
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	_ = os.Chtimes(path, old, old)

	if rep := n.call("assistant.send", map[string]any{
		"cwd": cwd, "launcher": "custom-claude-uuid", "text": "first", "task_execution": true,
		"permission_mode": proto.ModeDefault, "default_permission_mode": proto.ModeDefault,
	}); rep.result == "" {
		t.Fatalf("first send: %+v", rep)
	}
	if rep := n.call("assistant.send", map[string]any{
		"session_id": id, "cwd": cwd, "text": "keep the live mode", "task_execution": true,
		"default_permission_mode": proto.ModePlan,
	}); rep.result == "" {
		t.Fatalf("live send: %+v", rep)
	}
	sends := rp.conn.asked("session.send")
	if len(sends) != 2 {
		t.Fatalf("runtime sends: %s", sends)
	}
	var live struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal([]byte(sends[1]), &live); err != nil {
		t.Fatal(err)
	}
	if live.Mode != proto.ModeDefault {
		t.Fatalf("live UUID runtime mode = %q, want saved %q; send=%s", live.Mode, proto.ModeDefault, sends[1])
	}
}

func TestNonClaudeStoppedResumeKeepsLegacyMode(t *testing.T) {
	const id = "session-paseo-default"
	n, rp := assistantRuntime(t, "custom-runtime", "paseo", map[string]bool{"modes": true}, nil)
	cwd := runtimeHomeDir()
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{
				"session_id": id, "cwd": cwd, "status": "idle", "agent": "paseo",
				"capabilities": map[string]any{"permission_modes": []string{proto.ModeDefault, proto.ModePlan}},
			}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	if rep := n.call("assistant.send", map[string]any{
		"cwd": cwd, "launcher": "custom-runtime", "text": "first",
		"permission_mode": proto.ModeDefault, "default_permission_mode": proto.ModeDefault,
	}); rep.result == "" {
		t.Fatalf("first send: %+v", rep)
	}
	first := awaitRecord(n, id, func(r recordtest.Row) bool {
		return r.AppMode == proto.ModeDefault && !r.AppModeExplicit
	})
	if first.AppMode != proto.ModeDefault || first.AppModeExplicit {
		t.Fatalf("start did not retain the legacy inherited mode: %+v", first)
	}
	rp.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": id, "cwd": cwd, "status": "offline", "agent": "paseo",
		"capabilities": map[string]any{"permission_modes": []string{proto.ModeDefault, proto.ModePlan}},
	}}})
	n.untilRow("stopped runtime session", id, func(s proto.Session) bool { return s.Status == proto.StatusOffline })
	if rep := n.call("assistant.send", map[string]any{
		"session_id": id, "text": "resume", "default_permission_mode": proto.ModePlan,
	}); rep.result == "" {
		t.Fatalf("resume send: %+v", rep)
	}
	sends := rp.conn.asked("session.send")
	if len(sends) != 2 {
		t.Fatalf("runtime sends: %s", sends)
	}
	var resumed struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal([]byte(sends[1]), &resumed); err != nil {
		t.Fatal(err)
	}
	if resumed.Mode != proto.ModeDefault {
		t.Fatalf("stopped non-Claude resume mode = %q, want saved %q; send=%s", resumed.Mode, proto.ModeDefault, sends[1])
	}
	again := awaitRecord(n, id, func(r recordtest.Row) bool { return r.AppMode == proto.ModeDefault })
	if again.AppMode != proto.ModeDefault {
		t.Fatalf("manager default replaced the saved non-Claude mode: %+v", again)
	}
}

func TestClaudeRuntimeExplicitModeSurvivesStoppedResume(t *testing.T) {
	const id = "session-claude-explicit"
	n, rp := assistantRuntime(t, "custom-claude-explicit", "claude", nil, nil)
	cwd := runtimeHomeDir()
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": id, "cwd": cwd, "status": "idle", "agent": "claude"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	if rep := n.call("assistant.send", map[string]any{
		"cwd": cwd, "launcher": "custom-claude-explicit", "text": "explicit start",
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
	}); rep.result == "" {
		t.Fatalf("explicit start: %+v", rep)
	}
	rp.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": id, "cwd": cwd, "status": "offline", "agent": "claude",
	}}})
	n.untilRow("stopped explicit Claude runtime", id, func(s proto.Session) bool { return s.Status == proto.StatusOffline })
	if rep := n.call("assistant.send", map[string]any{
		"session_id": id, "text": "resume the explicit mode", "default_permission_mode": proto.ModeBypass,
	}); rep.result == "" {
		t.Fatalf("resume send: %+v", rep)
	}
	sends := rp.conn.asked("session.send")
	if len(sends) != 2 {
		t.Fatalf("runtime sends: %s", sends)
	}
	var resumed struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal([]byte(sends[1]), &resumed); err != nil {
		t.Fatal(err)
	}
	if resumed.Mode != proto.ModePlan {
		t.Fatalf("explicit runtime mode = %q, want %q; send=%s", resumed.Mode, proto.ModePlan, sends[1])
	}
	row := awaitRecord(n, id, func(r recordtest.Row) bool { return r.AppModeExplicit })
	if !row.AppModeExplicit {
		t.Fatalf("explicit runtime choice was not persisted: %+v", row)
	}
}

func TestSupervisionRuntimeDropsPolicyForOwnerMessagesButRefusesSupervision(t *testing.T) {
	n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
	dir := runtimeHomeDir()
	policy := prompts.RenderSupervisionInstructions()
	supervision := map[string]any{"launcher": "dsh", "cwd": dir, "text": "Review task evidence", "supervision_instructions": policy,
		"message_source": map[string]any{"kind": "supervision"}}
	for _, method := range []string{"assistant.send", "assistant.warm"} {
		p := maps.Clone(supervision)
		if method == "assistant.warm" {
			delete(p, "message_source") // a warm is nobody's message
		}
		rep := n.call(method, p)
		if method == "assistant.send" && rep.code != "assistant_supervision_runtime" {
			t.Fatalf("%s silently accepted a supervision message without its policy: %+v", method, rep)
		} else if method == "assistant.warm" && rep.result == "" {
			t.Fatalf("warming a runtime with a policy: %+v", rep)
		}
	}
	if len(rp.conn.asked("session.start")) != 0 || len(rp.conn.asked("session.send")) != 0 {
		t.Fatal("unsupported runtime started a supervisor without system instructions")
	}
	// The owner's message in a conversation the hub took for a supervisor is delivered, without the policy.
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": "session-a1", "cwd": dir, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	owner := map[string]any{"launcher": "dsh", "cwd": dir, "text": "Where are we?", "supervision_instructions": policy}
	if rep := n.call("assistant.send", owner); rep.result == "" {
		t.Fatalf("the owner's message to a runtime conversation was refused: %+v", rep)
	}
	sends := rp.conn.asked("session.send")
	if len(sends) != 1 || !strings.Contains(sends[0], "Where are we?") || strings.Contains(sends[0], "supervis") {
		t.Fatalf("the owner's message did not reach the runtime without the policy: %s", sends)
	}
	// A later message to the same conversation, resolved without a policy, is delivered as well.
	owner = map[string]any{"session_id": "session-a1", "launcher": "dsh", "cwd": dir, "text": "And now?", "resume_only": true, "supervision_instructions": policy}
	if rep := n.call("assistant.send", owner); rep.result == "" {
		t.Fatalf("the owner's next message was refused: %+v", rep)
	}
	if got := len(rp.conn.asked("session.send")); got != 2 {
		t.Fatalf("%d messages reached the runtime, want 2", got)
	}
	// And a supervision message to that conversation is still refused.
	supervision["session_id"] = "session-a1"
	if rep := n.call("assistant.send", supervision); rep.code != "assistant_supervision_runtime" {
		t.Fatalf("a supervision message to a runtime conversation = %+v", rep)
	}
	if got := len(rp.conn.asked("session.send")); got != 2 {
		t.Fatalf("a refused supervision message reached the runtime: %d sends", got)
	}
	if row := listedSessions(t, n)["session-a1"]; row.Capabilities != nil && row.Capabilities.SupervisionPolicy {
		t.Fatalf("non-capable runtime advertised supervision_policy capability: %+v", row.Capabilities)
	}
}
