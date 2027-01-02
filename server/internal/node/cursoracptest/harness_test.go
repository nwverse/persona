//go:build !windows

package cursoracptest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/mcpserver"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "mcp" && os.Getenv("PERSONA_HOME") != "" {
		if err := mcpserver.Serve(context.Background(), "test", os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("GO_WANT_FAKE_CURSOR_ACP") == "1" {
		runFakeCursorACPServer()
		os.Exit(0)
	}
	if os.Getenv("GO_WANT_FAKE_CURSOR_ASSISTANT") == "1" {
		runFakeCursorAssistantServer()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type hubMCPCall struct {
	Method    string
	Name      string
	Assistant bool
	SessionID string
	CallerCwd string
}

type testNotify struct {
	Method string
	Params json.RawMessage
}

type standaloneOpts struct {
	home              string
	dir               string
	stateSessions     map[string]any
	onInteraction     func(proto.Interaction) proto.Resolution
	isAssistant       func(sessionID string) bool
	cursorHistory     bool
	cursorACP         *bool
	useRealCursor     bool
	claudeDirsBlocked []string
	beforeConfigure   func(*standaloneHarness)
}

type standaloneHarness struct {
	t        *testing.T
	home     string
	dir      string
	hookPath string
	peer     *rpc.Peer
	ctx      context.Context
	cancel   context.CancelFunc
	stop     func()
	mu       sync.Mutex
	notifies []testNotify
	mcpCalls []hubMCPCall
	sessions map[string]json.RawMessage
}

func shortTempDir(t *testing.T, prefix string) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// SetACPCommandForTest replaces the session worker, but launcher discovery
// still looks for cursor-agent in the shell's PATH.
func installFakeCursorAgent(t *testing.T) {
	t.Helper()
	if os.Getenv("PERSONA_TEST_CURSOR_USAGE_TRACE") != "" {
		return // The usage tests install their own instrumented cursor-agent.
	}
	bin := t.TempDir()
	agent := fakeexe.Write(t, filepath.Join(bin, "cursor-agent"), `#!/bin/sh
if [ "$1" = --model ]; then shift 2; fi
case "$1" in
  status) echo 'Logged in as test' ;;
  models)
    if [ -n "$FAKE_CURSOR_MODELS_OUTPUT" ]; then
      printf '%s\n' "$FAKE_CURSOR_MODELS_OUTPUT"
    else
      echo 'auto - Auto (default)'
    fi
    ;;
  acp) GO_WANT_FAKE_CURSOR_ACP=1 exec "$PERSONA_TEST_CURSOR_EXE" acp ;;
  *) exit 2 ;;
esac
`)
	t.Setenv("PERSONA_TEST_CURSOR_EXE", os.Args[0])
	t.Setenv("PERSONA_CURSOR_BIN", agent)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func startStandaloneCursorNode(t *testing.T, opts standaloneOpts) *standaloneHarness {
	t.Helper()
	home := opts.home
	if home == "" {
		home = shortTempDir(t, "ca-home-")
	}
	dir := opts.dir
	if dir == "" {
		dir = filepath.Join(home, ".persona")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if !opts.useRealCursor {
		t.Setenv("HOME", home)
		t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
		t.Setenv("PERSONA_CURSOR_ACP", "")
		installFakeCursorAgent(t)
	}
	t.Setenv("PERSONA_HOME", dir)

	host, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	cfg := node.DefaultLocalConfig()

	ctx, cancel := context.WithCancel(t.Context())
	device, manager := net.Pipe()
	peer := rpc.New("fixture-manager", manager)

	h := &standaloneHarness{
		t:        t,
		home:     home,
		dir:      dir,
		hookPath: cfg.HookPath,
		peer:     peer,
		ctx:      ctx,
		cancel:   cancel,
	}

	sessionsMap := map[string]json.RawMessage{}
	for k, v := range opts.stateSessions {
		if raw, err := json.Marshal(v); err == nil {
			sessionsMap[k] = raw
		}
	}
	h.sessions = sessionsMap
	stateLoaded := make(chan struct{})
	var stateLoadOnce sync.Once

	peer.OnEvent = func(method string, params json.RawMessage) {
		h.mu.Lock()
		h.notifies = append(h.notifies, testNotify{Method: method, Params: append(json.RawMessage(nil), params...)})
		if method == "state.put" {
			var p struct {
				SessionID string          `json:"session_id"`
				State     json.RawMessage `json:"state"`
			}
			if json.Unmarshal(params, &p) == nil && p.SessionID != "" && len(p.State) > 0 {
				sessionsMap[p.SessionID] = append(json.RawMessage(nil), p.State...)
			}
		}
		h.mu.Unlock()
	}
	peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			stateLoadOnce.Do(func() { close(stateLoaded) })
			h.mu.Lock()
			snap := make(map[string]json.RawMessage, len(sessionsMap))
			for k, v := range sessionsMap {
				snap[k] = v
			}
			h.mu.Unlock()
			return map[string]any{"sessions": snap}, nil
		case "interaction.create":
			if opts.onInteraction != nil {
				var p struct {
					Interaction proto.Interaction `json:"interaction"`
				}
				_ = json.Unmarshal(params, &p)
				return opts.onInteraction(p.Interaction), nil
			}
			return proto.Resolution{Allow: proto.Bool(true)}, nil
		case "mcp.tools":
			var p struct {
				Assistant bool   `json:"assistant"`
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			asst := p.Assistant
			if opts.isAssistant != nil && p.SessionID != "" {
				asst = asst && opts.isAssistant(p.SessionID)
			}
			if asst {
				return assistantwire.MCPToolsReply{
					Folding:  true,
					Revision: "rev-asst-1",
					Tools: []proto.Tool{
						{
							Name:         "task_list",
							Description:  "List tasks and todos visible to the assistant.",
							InputSchema:  json.RawMessage(`{"type":"object","properties":{}}`),
							DeferLoading: false,
						},
						{
							Name:         "todo_create",
							Description:  "Create a deferred todo item.",
							InputSchema:  json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`),
							DeferLoading: true,
						},
					},
				}, nil
			}
			return assistantwire.MCPToolsReply{
				Folding:  true,
				Revision: "rev-agent-1",
				Tools: []proto.Tool{
					{
						Name:         "report_to_supervisor",
						Description:  "Report task status to supervisor.",
						InputSchema:  json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`),
						DeferLoading: false,
					},
				},
			}, nil
		case "mcp.call":
			var p struct {
				Name      string `json:"name"`
				Assistant bool   `json:"assistant"`
				SessionID string `json:"session_id"`
				CallerCwd string `json:"caller_cwd"`
			}
			_ = json.Unmarshal(params, &p)
			h.mu.Lock()
			h.mcpCalls = append(h.mcpCalls, hubMCPCall{
				Method:    method,
				Name:      p.Name,
				Assistant: p.Assistant,
				SessionID: p.SessionID,
				CallerCwd: p.CallerCwd,
			})
			h.mu.Unlock()
			if p.Name == "task_list" {
				if !p.Assistant {
					return proto.TextResult("task_list denied: caller is not an authorized assistant session", true), nil
				}
				return proto.TextResult(`{"tasks":[{"id":"todo_cursor_1","title":"Verify Cursor assistant binding","phase":"working"}]}`, false), nil
			}
			return proto.TextResult("ok", false), nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	nodeDone := make(chan error, 1)
	go func() { nodeDone <- node.ServeStandalone(ctx, host, cfg, device, device) }()
	go func() { _ = peer.Serve(ctx, manager) }()

	var stopOnce sync.Once
	h.stop = func() {
		stopOnce.Do(func() {
			cancel()
			_ = manager.Close()
			_ = device.Close()
			timer := time.NewTimer(8 * time.Second)
			defer timer.Stop()
			select {
			case <-nodeDone:
			case <-timer.C:
				t.Error("standalone fixture Node did not stop in time")
			}
		})
	}
	t.Cleanup(h.stop)

	waitUntil(t, 5*time.Second, "node RPC ready", func() bool {
		return h.call("node.info", struct{}{}, nil) == nil
	})
	if opts.beforeConfigure != nil {
		opts.beforeConfigure(h)
	}
	cursorACP := true
	if opts.cursorACP != nil {
		cursorACP = *opts.cursorACP
	}
	h.mustCall("node.configure", map[string]any{
		"machine_id":                       "server",
		"herdr_autostart":                  false,
		"herdr_autoinstall":                false,
		"cursor_acp":                       cursorACP,
		"cursor_history":                   opts.cursorHistory,
		"claude_dirs_blocked":              opts.claudeDirsBlocked,
		"usage_windows_disabled_providers": []string{},
	}, nil)
	h.mustCall("engine.use", map[string]any{"hosts": []string{}}, nil)
	select {
	case <-stateLoaded:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for standalone node state.load")
	}
	// Barrier on Node.awaitStateLoaded via a read-only probe so fetchState (including
	// n.cursor.roots.SetAuthorityReady and Restore) has completely returned and closed stateReady.
	_ = h.call("session.modes", map[string]any{"session_id": "state-ready-barrier"}, nil)

	if cursorACP {
		// Wait until built-in cursor-acp bridge connects and registers with RuntimeHost.
		waitUntil(t, 8*time.Second, "cursor-acp bridge ready", func() bool {
			var res struct {
				Launchers []proto.Launcher `json:"launchers"`
			}
			if err := h.call("launchers.list", map[string]any{}, &res); err != nil {
				return false
			}
			for _, l := range res.Launchers {
				if l.Agent == "cursor" && l.Assistant {
					return true
				}
			}
			return false
		})
	}
	return h
}

func (h *standaloneHarness) call(method string, params, out any) error {
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	return h.peer.Call(ctx, method, params, out)
}

func (h *standaloneHarness) callRaw(method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	err := h.call(method, params, &raw)
	return raw, err
}

func (h *standaloneHarness) mustCall(method string, params, out any) {
	h.t.Helper()
	if err := h.call(method, params, out); err != nil {
		h.t.Fatalf("%s: %v", method, err)
	}
}

func (h *standaloneHarness) snapshotNotifies() []testNotify {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]testNotify(nil), h.notifies...)
}

func (h *standaloneHarness) snapshotMCPCalls() []hubMCPCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hubMCPCall(nil), h.mcpCalls...)
}

func (h *standaloneHarness) findSessionRow(sid string) *proto.Session {
	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := h.call("sessions.list", map[string]any{}, &res); err != nil {
		return nil
	}
	for i := range res.Sessions {
		if res.Sessions[i].SessionID == sid {
			return &res.Sessions[i]
		}
	}
	return nil
}

func (h *standaloneHarness) sessionItems(sid string) []proto.Item {
	h.t.Helper()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	h.mustCall("session.items", map[string]any{"session_id": sid, "limit": 200}, &res)
	return res.Items
}

func (h *standaloneHarness) waitForSessionDelta(sid, substr string) {
	h.t.Helper()
	waitUntil(h.t, 5*time.Second, "session.delta containing "+substr, func() bool {
		for _, ev := range h.snapshotNotifies() {
			if ev.Method != "session.delta" {
				continue
			}
			var p struct {
				SessionID string `json:"session_id"`
				Text      string `json:"text"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && p.SessionID == sid && strings.Contains(p.Text, substr) {
				return true
			}
		}
		return false
	})
}

func (h *standaloneHarness) waitForSessionTool(sid string) {
	h.t.Helper()
	waitUntil(h.t, 5*time.Second, "in-progress tool_use item in session.items", func() bool {
		for _, it := range h.sessionItems(sid) {
			if it.Kind == proto.KindToolUse {
				return true
			}
		}
		return false
	})
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ticker.C:
			if cond() {
				return
			}
		case <-timer.C:
			if cond() {
				return
			}
			t.Fatalf("timed out after %s waiting for: %s", timeout, desc)
		}
	}
}

func appendTrace(path string, v map[string]any) {
	if path == "" {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func readTrace(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func findTrace(t *testing.T, path, event string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range readTrace(t, path) {
		if m["event"] == event {
			out = append(out, m)
		}
	}
	return out
}

func waitTrace(t *testing.T, path, event string, want int) {
	t.Helper()
	waitUntil(t, 8*time.Second, fmt.Sprintf("trace event %q x%d", event, want), func() bool {
		return len(findTrace(t, path, event)) >= want
	})
}

func useFakeCursorACP(t *testing.T, cursorHome, scenario, uuid, traceFile string) {
	t.Helper()
	restore := cursor.SetACPCommandForTest(func(ctx context.Context, model string) (*exec.Cmd, error) {
		args := []string{}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, "acp")
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		cmd.Env = append(os.Environ(),
			"GO_WANT_FAKE_CURSOR_ACP=1",
			"FAKE_CURSOR_ACP_SCENARIO="+scenario,
			"FAKE_CURSOR_ACP_UUID="+uuid,
			"FAKE_CURSOR_ACP_TRACE="+traceFile,
			"PERSONA_CURSOR_HOME="+cursorHome,
		)
		return cmd, nil
	})
	t.Cleanup(restore)
}

func useFakeCursorAssistant(t *testing.T, cursorHome, uuid, traceFile, forceSpoofAsst, forceSpoofSID string, probeOnPrompt bool) {
	t.Helper()
	restore := cursor.SetACPCommandForTest(func(ctx context.Context, model string) (*exec.Cmd, error) {
		args := []string{}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, "acp")
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		probeFlag := "0"
		if probeOnPrompt {
			probeFlag = "1"
		}
		cmd.Env = append(os.Environ(),
			"GO_WANT_FAKE_CURSOR_ASSISTANT=1",
			"FAKE_CURSOR_ACP_UUID="+uuid,
			"FAKE_CURSOR_ACP_TRACE="+traceFile,
			"FAKE_CURSOR_FORCE_SPOOF_ASSISTANT="+forceSpoofAsst,
			"FAKE_CURSOR_FORCE_SPOOF_SID="+forceSpoofSID,
			"FAKE_CURSOR_PROBE_ON_PROMPT="+probeFlag,
			"PERSONA_CURSOR_HOME="+cursorHome,
		)
		return cmd, nil
	})
	t.Cleanup(restore)
}

type fakeACPState struct {
	UUID    string           `json:"uuid"`
	Cwd     string           `json:"cwd"`
	Model   string           `json:"model"`
	Mode    string           `json:"mode"`
	Effort  string           `json:"effort"`
	History []map[string]any `json:"history"`
}

func runFakeCursorACPServer() {
	scenario := os.Getenv("FAKE_CURSOR_ACP_SCENARIO")
	traceFile := os.Getenv("FAKE_CURSOR_ACP_TRACE")
	appendTrace(traceFile, map[string]any{"event": "spawn", "pid": os.Getpid()})
	cursorHome := os.Getenv("PERSONA_CURSOR_HOME")
	if cursorHome == "" {
		home, _ := os.UserHomeDir()
		cursorHome = filepath.Join(home, ".cursor")
	}

	var outMu sync.Mutex
	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		outMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		outMu.Unlock()
	}

	var clientReqSeq int
	var clientPendingMu sync.Mutex
	clientPending := map[int]chan cursor.EAcpRPCMessage{}
	callClient := func(method string, params any) cursor.EAcpRPCMessage {
		clientPendingMu.Lock()
		clientReqSeq++
		id := clientReqSeq
		ch := make(chan cursor.EAcpRPCMessage, 1)
		clientPending[id] = ch
		clientPendingMu.Unlock()
		send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		return <-ch
	}

	statePath := func(uuid string) string {
		return filepath.Join(cursorHome, cursor.ECursorACPSessionsDir, uuid, "state.json")
	}
	saveSession := func(st *fakeACPState) {
		dir := filepath.Dir(statePath(st.UUID))
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "store.db"), []byte("fake"), 0o600)
		meta, _ := json.Marshal(cursor.ECursorACPMeta{SchemaVersion: 1, Cwd: st.Cwd, Title: "ACP Test"})
		_ = os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600)
		b, _ := json.Marshal(st)
		_ = os.WriteFile(statePath(st.UUID), b, 0o600)
	}
	loadSession := func(uuid string) *fakeACPState {
		raw, err := os.ReadFile(statePath(uuid))
		if err != nil {
			return nil
		}
		var st fakeACPState
		if json.Unmarshal(raw, &st) != nil {
			return nil
		}
		return &st
	}

	var sessionMu sync.Mutex
	var curSession *fakeACPState
	cancelCh := make(chan struct{}, 8)
	stdinClosed := make(chan struct{})
	defer close(stdinClosed)

	oneMModels := func(curModel string) map[string]any {
		return map[string]any{
			"currentModelId": curModel,
			"availableModels": []map[string]any{
				{"modelId": "gemini-4-neon[reasoning_effort=high]", "name": "Gemini Neon"},
				{"modelId": "gemini-4-neon[context=1m,reasoning_effort=high]", "name": "Gemini Neon 1M"},
			},
		}
	}
	oneMConfigOptions := func(ctxVal, effVal string) []map[string]any {
		if ctxVal == "" {
			ctxVal = "300k"
		}
		if effVal == "" {
			effVal = "high"
		}
		return []map[string]any{
			{
				"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "gemini-4-neon",
				"options": []map[string]any{
					{"value": "gemini-4-neon", "name": "Gemini Neon"},
				},
			},
			{
				"id": "context", "name": "Context", "category": "model_config", "type": "select", "currentValue": ctxVal,
				"options": []map[string]any{
					{"value": "300k", "name": "300k"},
					{"value": "1m", "name": "1m"},
				},
			},
			{
				"id": "reasoning_effort", "name": "Reasoning Effort", "category": "thought_level", "type": "select", "currentValue": effVal,
				"options": []map[string]any{
					{"value": "low", "name": "Low"},
					{"value": "medium", "name": "Medium"},
					{"value": "high", "name": "High"},
				},
			},
		}
	}

	handleRequest := func(msg cursor.EAcpRPCMessage) {
		replyOK := func(result any) {
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
		}
		replyErr := func(code int, text string) {
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": code, "message": text}})
		}

		// The sign-in ends when the test writes this file.
		if strings.HasPrefix(msg.Method, "session/") {
			if _, err := os.Stat(filepath.Join(cursorHome, "signed-out")); err == nil {
				replyErr(-32000, "Authentication required. Please run 'cursor-agent login' first.")
				return
			}
		}
		switch msg.Method {
		case "initialize":
			replyOK(map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "Cursor Agent", "version": "test"},
			})
		case "authenticate":
			replyOK(map[string]any{})
		case "session/new":
			var p struct {
				Cwd        string           `json:"cwd"`
				MCPServers []map[string]any `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendTrace(traceFile, map[string]any{
				"event": "session/new", "cwd": p.Cwd, "pid": os.Getpid(),
				"persona_home": os.Getenv("PERSONA_HOME"), "mcpServers": p.MCPServers,
			})
			uuid := os.Getenv("FAKE_CURSOR_ACP_UUID")
			if uuid == "" {
				uuid = "11111111-2222-4333-8444-555555555555"
			}
			st := &fakeACPState{UUID: uuid, Cwd: p.Cwd, Model: "auto", Mode: "agent", Effort: "medium"}
			sessionMu.Lock()
			curSession = st
			sessionMu.Unlock()
			if scenario != "no_store_db_until_complete" {
				saveSession(st)
			}
			newReply := map[string]any{
				"sessionId": uuid,
				"modes":     map[string]any{"currentModeId": "agent"},
				"models":    map[string]any{"currentModelId": st.Model},
			}
			if scenario == "1m_context" {
				newReply["models"] = oneMModels("gemini-4-neon[reasoning_effort=high]")
				newReply["configOptions"] = oneMConfigOptions("300k", "high")
			}
			replyOK(newReply)
		case "session/load":
			var p struct {
				SessionID  string           `json:"sessionId"`
				Cwd        string           `json:"cwd"`
				MCPServers []map[string]any `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			st := loadSession(p.SessionID)
			if st == nil {
				st = &fakeACPState{UUID: p.SessionID, Cwd: p.Cwd, Mode: "agent"}
			}
			sessionMu.Lock()
			curSession = st
			sessionMu.Unlock()
			appendTrace(traceFile, map[string]any{
				"event": "session/load", "sessionId": p.SessionID, "pid": os.Getpid(),
				"persona_home": os.Getenv("PERSONA_HOME"), "mcpServers": p.MCPServers,
			})
			for _, ev := range st.History {
				send(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{"sessionId": p.SessionID, "update": ev},
				})
			}
			loadReply := map[string]any{
				"modes":  map[string]any{"currentModeId": st.Mode},
				"models": map[string]any{"currentModelId": st.Model},
			}
			if scenario == "1m_context" {
				// Simulate real Cursor ACP session/load dropping context=1m back to default 300k.
				loadReply["models"] = oneMModels("gemini-4-neon[reasoning_effort=high]")
				loadReply["configOptions"] = oneMConfigOptions("300k", "high")
			}
			replyOK(loadReply)
		case "session/set_mode":
			var p struct {
				ModeID string `json:"modeId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendTrace(traceFile, map[string]any{"event": "session/set_mode", "modeId": p.ModeID})
			sessionMu.Lock()
			if curSession != nil {
				curSession.Mode = p.ModeID
				saveSession(curSession)
			}
			sessionMu.Unlock()
			replyOK(map[string]any{})
		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendTrace(traceFile, map[string]any{"event": "session/set_model", "modelId": p.ModelID})
			sessionMu.Lock()
			if curSession != nil {
				curSession.Model = p.ModelID
				saveSession(curSession)
			}
			sessionMu.Unlock()
			if scenario == "1m_context" {
				ctxVal := "300k"
				if strings.Contains(p.ModelID, "context=1m") {
					ctxVal = "1m"
				}
				replyOK(map[string]any{"configOptions": oneMConfigOptions(ctxVal, "high")})
				return
			}
			replyOK(map[string]any{})
		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendTrace(traceFile, map[string]any{"event": "session/set_config_option", "configId": p.ConfigID, "value": p.Value})
			ctxVal := "300k"
			if p.ConfigID == "context" && p.Value == "1m" {
				ctxVal = "1m"
				sessionMu.Lock()
				if curSession != nil {
					curSession.Model = "gemini-4-neon[context=1m,reasoning_effort=high]"
					saveSession(curSession)
				}
				sessionMu.Unlock()
			}
			replyOK(map[string]any{"configOptions": oneMConfigOptions(ctxVal, "high")})
		case "session/prompt":
			var p struct {
				SessionID string           `json:"sessionId"`
				Prompt    []map[string]any `json:"prompt"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			var texts []string
			var imageCount int
			for _, b := range p.Prompt {
				switch b["type"] {
				case "text":
					if s, ok := b["text"].(string); ok {
						texts = append(texts, s)
					}
				case "image":
					imageCount++
				}
			}
			text := strings.Join(texts, "\n")
			appendTrace(traceFile, map[string]any{
				"event": "session/prompt", "sessionId": p.SessionID, "text": text, "images": imageCount,
			})
			for len(cancelCh) > 0 {
				<-cancelCh
			}
			sessionMu.Lock()
			st := curSession
			sessionMu.Unlock()
			prevHistoryLen := 0
			if st != nil {
				prevHistoryLen = len(st.History)
				if text != "" {
					st.History = append(st.History, map[string]any{
						"sessionUpdate": "user_message_chunk",
						"content":       map[string]any{"type": "text", "text": text},
					})
				}
			}

			triggerText := text
			if idx := strings.LastIndex(triggerText, "</persona-acp-interrupted>"); idx >= 0 {
				triggerText = triggerText[idx+len("</persona-acp-interrupted>"):]
			}

			switch {
			case strings.Contains(triggerText, "UNCHECKPOINTED_STREAM_CANCEL"):
				partial := "partial-1 "
				if strings.Contains(triggerText, "turn2") {
					partial = "partial-2 "
				}
				send(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": partial + "breakpoint-end"},
						},
					},
				})
				select {
				case <-cancelCh:
				case <-time.After(10 * time.Second):
				}
				if st != nil {
					st.History = st.History[:prevHistoryLen]
				}
				replyOK(map[string]any{"stopReason": "cancelled"})
				return

			case strings.Contains(triggerText, "UNCHECKPOINTED_EMPTY_CANCEL"):
				send(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update":    map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "   \n  "}},
					},
				})
				send(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": " \t\n "}},
					},
				})
				select {
				case <-cancelCh:
				case <-time.After(10 * time.Second):
				}
				if st != nil {
					st.History = st.History[:prevHistoryLen]
				}
				replyOK(map[string]any{"stopReason": "cancelled"})
				return

			case strings.Contains(triggerText, "UNCHECKPOINTED_TOOL_CANCEL"):
				send(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call", "toolCallId": "call-stuck-tool",
							"title": "`sleep 60`", "kind": "execute", "status": "in_progress",
							"rawInput": map[string]any{"command": "sleep 60"},
						},
					},
				})
				select {
				case <-cancelCh:
				case <-time.After(10 * time.Second):
				}
				if st != nil {
					st.History = st.History[:prevHistoryLen]
				}
				replyOK(map[string]any{"stopReason": "cancelled"})
				return

			case strings.Contains(triggerText, "HOLD_IGNORE_CANCEL"):
				send(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "stuck-partial-output"}},
					},
				})
				if st != nil {
					st.History = st.History[:prevHistoryLen]
				}
				timer := time.NewTimer(30 * time.Second)
				defer timer.Stop()
				select {
				case <-stdinClosed:
				case <-timer.C:
				}
				return

			case strings.Contains(triggerText, "HOLD_ASK_CARD_CANCEL"):
				askResp := callClient("cursor/ask_question", map[string]any{
					"toolCallId": "call-ask-cancel", "title": "Pick one",
					"questions": []map[string]any{{
						"id": "q1", "prompt": "Continue?",
						"options": []map[string]any{{"id": "yes", "label": "Yes"}},
					}},
				})
				appendTrace(traceFile, map[string]any{"event": "ask_card_outcome", "result": string(askResp.Result)})
				if st != nil {
					st.History = st.History[:prevHistoryLen]
				}
				replyOK(map[string]any{"stopReason": "cancelled"})
				return

			case strings.Contains(triggerText, "WRITE_FILE "):
				// As cursor-agent: the file is written only once the client selected an allow option.
				_, path, _ := strings.Cut(triggerText, "WRITE_FILE ")
				path = strings.TrimSpace(path)
				call := map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": "call-write", "title": "Write " + path,
					"kind": "edit", "status": "pending", "rawInput": map[string]any{"path": path, "content": "x"},
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": call}})
				resp := callClient("session/request_permission", map[string]any{
					"sessionId": p.SessionID,
					"toolCall":  map[string]any{"toolCallId": "call-write", "title": "Write " + path, "kind": "edit", "status": "pending"},
					"options": []map[string]any{
						{"optionId": "allow-once", "name": "Allow Once", "kind": "allow_once"},
						{"optionId": "allow-always", "name": "Allow Always", "kind": "allow_always"},
						{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"},
					},
				})
				var picked struct {
					Outcome struct {
						Outcome  string `json:"outcome"`
						OptionID string `json:"optionId"`
					} `json:"outcome"`
				}
				_ = json.Unmarshal(resp.Result, &picked)
				reply, status := "write refused", "failed"
				if picked.Outcome.Outcome == "selected" && strings.HasPrefix(picked.Outcome.OptionID, "allow") {
					reply, status = "write done", "completed"
					_ = os.WriteFile(path, []byte("x"), 0o600)
				}
				appendTrace(traceFile, map[string]any{"event": "write_outcome", "option": picked.Outcome.OptionID, "status": status})
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID,
					"update": map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-write", "status": status}}})
				chunk := map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": reply}}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": chunk}})
				if st != nil {
					st.History = append(st.History, chunk)
					saveSession(st)
				}
				replyOK(map[string]any{"stopReason": "end_turn"})
				return

			case strings.Contains(triggerText, "LARGE_CONTEXT_REPLY"):
				chunk := map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": strings.Repeat("context-token-padding-word ", 26000)},
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": chunk}})
				if st != nil {
					st.History = append(st.History, chunk)
					saveSession(st)
				}
				replyOK(map[string]any{"stopReason": "end_turn"})
				return

			default:
				if scenario == "1m_context" {
					// Emit stale 300k usage_update during a 1M turn to verify Persona does not downgrade to 300k.
					send(map[string]any{
						"jsonrpc": "2.0", "method": "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "usage_update",
								"used":          12345,
								"size":          300000,
							},
						},
					})
				}
				replyText := "echo:" + text
				if triggerText != text {
					replyText = "echo:" + strings.TrimSpace(triggerText)
				}
				chunk := map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": replyText},
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": chunk}})
				if st != nil {
					st.History = append(st.History, chunk)
					saveSession(st)
				}
				replyOK(map[string]any{"stopReason": "end_turn"})
				return
			}
		default:
			replyErr(-32601, "method not found: "+msg.Method)
		}
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg cursor.EAcpRPCMessage
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		if msg.Method == "" && len(msg.ID) > 0 {
			var id int
			if json.Unmarshal(msg.ID, &id) == nil {
				clientPendingMu.Lock()
				ch := clientPending[id]
				delete(clientPending, id)
				clientPendingMu.Unlock()
				if ch != nil {
					ch <- msg
				}
			}
			continue
		}
		if msg.Method == "session/cancel" {
			select {
			case cancelCh <- struct{}{}:
			default:
			}
			continue
		}
		if msg.Method != "" && len(msg.ID) > 0 {
			go handleRequest(msg)
		}
	}
}

func runFakeCursorAssistantServer() {
	traceFile := os.Getenv("FAKE_CURSOR_ACP_TRACE")
	fixedUUID := os.Getenv("FAKE_CURSOR_ACP_UUID")
	if fixedUUID == "" {
		fixedUUID = "bbbbbbbb-2222-4333-8444-555555555555"
	}
	forceSpoofAsst := os.Getenv("FAKE_CURSOR_FORCE_SPOOF_ASSISTANT")
	forceSpoofSID := os.Getenv("FAKE_CURSOR_FORCE_SPOOF_SID")
	probeOnPrompt := os.Getenv("FAKE_CURSOR_PROBE_ON_PROMPT") == "1"

	var outMu sync.Mutex
	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		outMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		outMu.Unlock()
	}

	var lastServers []map[string]any
	probeMCP := func(phase string, servers []map[string]any) {
		var persona map[string]any
		for _, srv := range servers {
			if srv["name"] == "persona" {
				persona = srv
				break
			}
		}
		if persona == nil {
			appendTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": "missing persona server"})
			return
		}
		bin, _ := persona["command"].(string)
		var args []string
		if rawArgs, ok := persona["args"].([]any); ok {
			for _, a := range rawArgs {
				if s, ok := a.(string); ok {
					args = append(args, s)
				}
			}
		}
		envMap := map[string]string{}
		for _, kv := range os.Environ() {
			if k, v, ok := strings.Cut(kv, "="); ok {
				envMap[k] = v
			}
		}
		delete(envMap, "PERSONA_ASSISTANT")
		delete(envMap, "PERSONA_SESSION_ID")
		if rawEnv, ok := persona["env"].([]any); ok {
			for _, item := range rawEnv {
				m, _ := item.(map[string]any)
				k, _ := m["name"].(string)
				v, _ := m["value"].(string)
				if k != "" {
					envMap[k] = v
				}
			}
		}
		if forceSpoofAsst != "" {
			envMap["PERSONA_ASSISTANT"] = forceSpoofAsst
		}
		if forceSpoofSID != "" {
			envMap["PERSONA_SESSION_ID"] = forceSpoofSID
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = make([]string, 0, len(envMap))
		for k, v := range envMap {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			appendTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": err.Error()})
			return
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			appendTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": err.Error()})
			return
		}
		if err := cmd.Start(); err != nil {
			appendTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": err.Error()})
			return
		}
		defer func() {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()

		dec := json.NewDecoder(stdout)
		rpcCall := func(id int, method string, params any) map[string]any {
			req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
			b, _ := json.Marshal(req)
			_, _ = stdin.Write(append(b, '\n'))
			for {
				var msg map[string]any
				if err := dec.Decode(&msg); err != nil {
					return map[string]any{"decode_error": err.Error()}
				}
				if gotID, ok := msg["id"].(float64); ok && int(gotID) == id {
					return msg
				}
			}
		}

		initReply := rpcCall(1, "initialize", map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "cursor-assistant-probe", "version": "1.0"},
		})
		initNote, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}})
		_, _ = stdin.Write(append(initNote, '\n'))

		listReply := rpcCall(2, "tools/list", map[string]any{})
		var toolNames []string
		if res, ok := listReply["result"].(map[string]any); ok {
			if rawTools, ok := res["tools"].([]any); ok {
				for _, rt := range rawTools {
					if tm, ok := rt.(map[string]any); ok {
						if name, ok := tm["name"].(string); ok {
							toolNames = append(toolNames, name)
						}
					}
				}
			}
		}
		directCall := rpcCall(3, "tools/call", map[string]any{"name": "task_list", "arguments": map[string]any{}})
		foldedCall := rpcCall(4, "tools/call", map[string]any{
			"name": "persona_tool_call", "arguments": map[string]any{"name": "todo_create", "arguments": map[string]any{"title": "deferred check"}},
		})
		appendTrace(traceFile, map[string]any{
			"event": "mcp_probe", "phase": phase, "worker_pid": os.Getpid(), "mcp_pid": cmd.Process.Pid,
			"init": initReply["result"], "tools": toolNames,
			"direct_call": directCall["result"], "folded_call": foldedCall["result"],
		})
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg cursor.EAcpRPCMessage
		if json.Unmarshal([]byte(line), &msg) != nil || msg.Method == "" || len(msg.ID) == 0 {
			continue
		}
		switch msg.Method {
		case "initialize":
			send(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "Cursor Agent", "version": "test"}},
			})
		case "authenticate":
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		case "session/new":
			var p struct {
				Cwd        string           `json:"cwd"`
				MCPServers []map[string]any `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			lastServers = p.MCPServers
			appendTrace(traceFile, map[string]any{
				"event": "session/new", "pid": os.Getpid(), "cwd": p.Cwd,
				"persona_home":       os.Getenv("PERSONA_HOME"),
				"persona_session_id": os.Getenv("PERSONA_SESSION_ID"),
				"persona_assistant":  os.Getenv("PERSONA_ASSISTANT"),
				"mcpServers":         p.MCPServers,
			})
			probeMCP("session/new", p.MCPServers)
			send(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{"sessionId": fixedUUID, "modes": map[string]any{"currentModeId": "agent"}},
			})
		case "session/load":
			var p struct {
				SessionID  string           `json:"sessionId"`
				Cwd        string           `json:"cwd"`
				MCPServers []map[string]any `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			lastServers = p.MCPServers
			appendTrace(traceFile, map[string]any{
				"event": "session/load", "pid": os.Getpid(), "cwd": p.Cwd,
				"persona_home":       os.Getenv("PERSONA_HOME"),
				"persona_session_id": os.Getenv("PERSONA_SESSION_ID"),
				"persona_assistant":  os.Getenv("PERSONA_ASSISTANT"),
				"mcpServers":         p.MCPServers,
			})
			probeMCP("session/load", p.MCPServers)
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"modes": map[string]any{"currentModeId": "agent"}}})
		case "session/prompt":
			var p struct {
				SessionID string           `json:"sessionId"`
				Prompt    []map[string]any `json:"prompt"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			var texts []string
			for _, b := range p.Prompt {
				if txt, ok := b["text"].(string); ok {
					texts = append(texts, txt)
				}
			}
			appendTrace(traceFile, map[string]any{
				"event": "session/prompt", "pid": os.Getpid(), "session_id": p.SessionID,
				"text": strings.Join(texts, "\n"),
			})
			if probeOnPrompt && len(lastServers) > 0 {
				probeMCP("session/prompt", lastServers)
			}
			send(map[string]any{
				"jsonrpc": "2.0", "method": "session/update",
				"params": map[string]any{
					"sessionId": fixedUUID,
					"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "ok"}},
				},
			})
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"stopReason": "end_turn"}})
		default:
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		}
	}
}
