//go:build !node_shard || node_cursoracp

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestCursorACPAssistantHelperProcess acts as a deterministic fake `cursor-agent acp`
// worker that spawns the injected `personad mcp` subprocess DURING `session/new` / `session/load`
// (matching real cursor-agent startup timing) and also supports exercising `mcp.call` during `session/prompt`.
func TestCursorACPAssistantHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FAKE_CURSOR_ASSISTANT") != "1" {
		return
	}
	defer os.Exit(0)

	traceFile := os.Getenv("FAKE_CURSOR_ACP_TRACE")
	fixedUUID := cmpOrString(os.Getenv("FAKE_CURSOR_ACP_UUID"), "bbbbbbbb-2222-4333-8444-555555555555")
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
			appendCursorACPTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": "missing persona server"})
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
		// Start from clean Persona identity vars unless injected via mcpServers.env.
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
			appendCursorACPTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": err.Error()})
			return
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			appendCursorACPTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": err.Error()})
			return
		}
		if err := cmd.Start(); err != nil {
			appendCursorACPTrace(traceFile, map[string]any{"event": "mcp_probe", "phase": phase, "error": err.Error()})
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

		directCall := rpcCall(3, "tools/call", map[string]any{
			"name":      "task_list",
			"arguments": map[string]any{},
		})
		foldedCall := rpcCall(4, "tools/call", map[string]any{
			"name": "persona_tool_call",
			"arguments": map[string]any{
				"name":      "task_list",
				"arguments": map[string]any{},
			},
		})

		appendCursorACPTrace(traceFile, map[string]any{
			"event":       "mcp_probe",
			"phase":       phase,
			"worker_pid":  os.Getpid(),
			"mcp_pid":     cmd.Process.Pid,
			"init":        initReply["result"],
			"tools":       toolNames,
			"direct_call": directCall["result"],
			"folded_call": foldedCall["result"],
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
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "Cursor Agent", "version": "test"},
				},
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
			appendCursorACPTrace(traceFile, map[string]any{
				"event":              "session/new",
				"pid":                os.Getpid(),
				"cwd":                p.Cwd,
				"persona_home":       os.Getenv("PERSONA_HOME"),
				"persona_session_id": os.Getenv("PERSONA_SESSION_ID"),
				"persona_assistant":  os.Getenv("PERSONA_ASSISTANT"),
				"mcpServers":         p.MCPServers,
			})
			// Probe MCP BEFORE replying to session/new to prove pre-tool startup binding has zero race window.
			probeMCP("session/new", p.MCPServers)
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"sessionId": fixedUUID,
					"modes":     map[string]any{"currentModeId": "agent"},
				},
			})
		case "session/load":
			var p struct {
				SessionID  string           `json:"sessionId"`
				Cwd        string           `json:"cwd"`
				MCPServers []map[string]any `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			lastServers = p.MCPServers
			appendCursorACPTrace(traceFile, map[string]any{
				"event":              "session/load",
				"pid":                os.Getpid(),
				"cwd":                p.Cwd,
				"persona_home":       os.Getenv("PERSONA_HOME"),
				"persona_session_id": os.Getenv("PERSONA_SESSION_ID"),
				"persona_assistant":  os.Getenv("PERSONA_ASSISTANT"),
				"mcpServers":         p.MCPServers,
			})
			probeMCP("session/load", p.MCPServers)
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"modes": map[string]any{"currentModeId": "agent"},
				},
			})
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
			appendCursorACPTrace(traceFile, map[string]any{
				"event":      "session/prompt",
				"pid":        os.Getpid(),
				"session_id": p.SessionID,
				"text":       strings.Join(texts, "\n"),
			})
			if probeOnPrompt && len(lastServers) > 0 {
				probeMCP("session/prompt", lastServers)
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": fixedUUID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "ok"},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"stopReason": "end_turn"},
			})
		default:
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		}
	}
}

func useFakeCursorAssistant(t *testing.T, cursorHome, uuid, traceFile, forceSpoofAsst, forceSpoofSID string, probeOnPrompt bool) {
	t.Helper()
	restore0 := setCursorACPCommandForTest(func(ctx context.Context, model string) (*exec.Cmd, error) {
		args := []string{"-test.run=^TestCursorACPAssistantHelperProcess$", "--"}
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
	t.Cleanup(restore0)
}

func TestCursorACPAssistantDefaultEnabledAndKillSwitches(t *testing.T) {
	t.Setenv("PERSONA_CURSOR_ACP", "")

	home := shortTempDir(t)
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(home, "trace.jsonl")
	useFakeCursorACP(t, cursorHome, "normal", "cccccccc-1111-4222-8333-444444444444", traceFile)

	n, rh, _, _ := setupCursorACPTestNode(t, home, nil)
	n.bin = "/usr/local/bin/personad-test"

	// 1. Unconfigured node with ACP enabled and cursor-acp bridge connected is capable by default
	// and advertises Assistant=true on launchers.list without starting any Cursor session first.
	if !n.cursorACPEnabled() || !n.cursorAssistantCapable() {
		t.Fatal("cursorACPEnabled/cursorAssistantCapable = false by default with bridge connected, want true")
	}
	if capped := n.withCursorAssistantCap([]proto.Launcher{{Name: "cursor", Agent: "cursor", Source: "zshrc"}}); !capped[0].Assistant {
		t.Fatal("withCursorAssistantCap advertised Assistant=false by default while bridge is connected")
	}

	launcherCache.Lock()
	origCache := slices.Clone(launcherCache.list)
	launcherCache.list = []proto.Launcher{{Name: "cursor", Agent: "cursor", Source: "zshrc"}}
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.list = origCache
		launcherCache.Unlock()
	})
	readListedCursorAssistant := func() bool {
		t.Helper()
		raw, err := nodeCall(t, n, "launchers.list", map[string]any{"cache_only": true})
		if err != nil {
			t.Fatalf("launchers.list: %v", err)
		}
		var out struct {
			Launchers []proto.Launcher `json:"launchers"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode launchers.list: %v", err)
		}
		for _, l := range out.Launchers {
			if l.Name == "cursor" {
				return l.Assistant
			}
		}
		t.Fatalf("cursor missing from launchers.list: %+v", out.Launchers)
		return false
	}
	if !readListedCursorAssistant() {
		t.Fatal("launchers.list did not advertise Assistant=true by default on capable node")
	}

	// 2. Legacy node.configure {"cursor_assistant": false} and legacy env vars are ignored cleanly
	// without error, without disabling capability, and without wiping knownClaudeDirs.
	n.cdirs = newClaudeDirs()
	n.setKnownClaudeDirsWithExplicit([]string{"/keep/me"}, nil)
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_assistant": false}); err != nil {
		t.Fatalf("legacy node.configure cursor_assistant=false: %v", err)
	}
	n.cdirs.mu.Lock()
	gotKnown := slices.Clone(n.cdirs.known)
	n.cdirs.mu.Unlock()
	if !slices.Equal(gotKnown, []string{"/keep/me"}) {
		t.Fatalf("knownClaudeDirs wiped on legacy cursor_assistant partial configure: got %v, want [/keep/me]", gotKnown)
	}
	t.Setenv("PERSONA_CURSOR_ASSISTANT", "0")
	t.Setenv("PERSONA_CURSOR_ASSISTANT_POC", "false")
	if !n.cursorACPEnabled() || !n.cursorAssistantCapable() || !readListedCursorAssistant() {
		t.Fatal("legacy cursor_assistant configure/env must be ignored while cursor-acp bridge is enabled and connected")
	}
	t.Setenv("PERSONA_CURSOR_ASSISTANT", "")
	t.Setenv("PERSONA_CURSOR_ASSISTANT_POC", "")

	// 3. Disabling the cursor-acp master switch (node.configure {"cursor_acp": false}) disables capability
	// and fails closed everywhere.
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_acp": false}); err != nil {
		t.Fatalf("node.configure cursor_acp=false: %v", err)
	}
	if n.cursorACPEnabled() || n.cursorAssistantCapable() {
		t.Fatal("cursorACPEnabled/cursorAssistantCapable = true after cursor_acp=false, want false")
	}
	capped := n.withCursorAssistantCap([]proto.Launcher{{Name: "cursor", Agent: "cursor", Source: "zshrc", Assistant: true}})
	if capped[0].Assistant {
		t.Fatal("withCursorAssistantCap advertised Assistant=true while cursor_acp is disabled")
	}
	if readListedCursorAssistant() {
		t.Fatal("launchers.list advertised Assistant=true while cursor_acp is disabled")
	}

	// Real assistant.send with launcher=cursor must fail closed when cursor-acp is disabled.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"launcher": "cursor",
		"text":     "hello",
	}); err == nil || !strings.Contains(err.Error(), cursor.ErrAssistantDisabled.Error()) {
		t.Fatalf("assistant.send(cursor) while cursor_acp disabled = %v, want disabled error", err)
	}

	// Direct helper and bridge requests carrying assistant identity must fail closed when disabled.
	if _, err := n.startCursorACPAssistant(context.Background(), "700bc3fd-1c79-42e5-ac90-58d32b90a2a2", runtimeStartParams{Cwd: workDir}); !errors.Is(err, cursor.ErrAssistantDisabled) {
		t.Fatalf("startCursorACPAssistant err = %v, want %v", err, cursor.ErrAssistantDisabled)
	}

	rh.cursorACP().mu.Lock()
	bridge := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	if bridge == nil {
		t.Fatal("cursorACPBridge not active")
	}
	for _, payload := range []map[string]any{
		{"cwd": workDir, "assistant_session_id": "700bc3fd-1c79-42e5-ac90-58d32b90a2a2"},
		{"cwd": workDir, "assistant_bind_self": true},
	} {
		rawParams, _ := json.Marshal(payload)
		if _, err := bridge.HandleStartForTest(context.Background(), rawParams); err == nil || !strings.Contains(err.Error(), cursor.ErrAssistantDisabled.Error()) {
			t.Fatalf("bridge.HandleStartForTest(%v) when cursor_acp disabled = %v, want disabled error", payload, err)
		}
	}

	// Re-enable cursor-acp master switch and verify ordinary session.start still stays unbound.
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_acp": true}); err != nil {
		t.Fatalf("node.configure cursor_acp=true: %v", err)
	}
	if !n.cursorACPEnabled() || !n.cursorAssistantCapable() || !readListedCursorAssistant() {
		t.Fatal("expected cursor assistant capable after re-enabling cursor_acp")
	}

	// Normal Cursor ACP start does not inject PERSONA_ASSISTANT and is denied by mcpAssistantOf.
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"prompt":   "hello",
	}); err != nil {
		t.Fatalf("session.start: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/new", 1)
	newEntry := findCursorACPTraceEntries(t, traceFile, "session/new")[0]
	workerPID := int(newEntry["pid"].(float64))

	if gotSID, gotRT, ok := n.mcpAssistantOf(999901, nil, func(pid int) (int, error) {
		if pid == 999901 {
			return workerPID, nil
		}
		if pid == workerPID {
			return os.Getpid(), nil
		}
		return 1, nil
	}, "700bc3fd-1c79-42e5-ac90-58d32b90a2a2"); ok || gotSID != "" || gotRT != nil {
		t.Fatalf("mcpAssistantOf on unbound worker = (%q, %v, %v), want (\"\", nil, false)", gotSID, gotRT, ok)
	}

	// 4. Remaining ACP kill-switches (PERSONA_CURSOR_ACP=0, cursor-acp.off) disable capability.
	t.Setenv("PERSONA_CURSOR_ACP", "0")
	if n.cursorACPEnabled() || n.cursorAssistantCapable() || readListedCursorAssistant() {
		t.Fatal("PERSONA_CURSOR_ACP=0 must disable cursor assistant")
	}
	t.Setenv("PERSONA_CURSOR_ACP", "")
	if !n.cursorAssistantCapable() || !readListedCursorAssistant() {
		t.Fatal("cursor assistant should recover once PERSONA_CURSOR_ACP is cleared")
	}

	offMarker := filepath.Join(n.dir, "cursor-acp.off")
	if err := os.WriteFile(offMarker, []byte("off\n"), 0o600); err != nil {
		t.Fatalf("write cursor-acp.off: %v", err)
	}
	if n.cursorACPEnabled() || n.cursorAssistantCapable() || readListedCursorAssistant() {
		t.Fatal("cursor-acp.off marker must disable cursor assistant")
	}
	if err := os.Remove(offMarker); err != nil {
		t.Fatalf("remove cursor-acp.off: %v", err)
	}
	if !n.cursorAssistantCapable() || !readListedCursorAssistant() {
		t.Fatal("cursor assistant should be capable again once cursor-acp.off is removed")
	}

	// 5. Disconnecting the cursor-acp bridge removes advertised capability even though ACP remains enabled.
	rh.stopCursorACPBridge("test bridge offline")
	pollCursorACPCondition(t, 5*time.Second, 15*time.Millisecond, func() bool {
		return n.cursorACPRuntime() == nil
	})
	if !n.cursorACPEnabled() {
		t.Fatal("cursorACPEnabled should remain true when only bridge disconnects")
	}
	if n.cursorAssistantCapable() || readListedCursorAssistant() {
		t.Fatal("cursorAssistantCapable/launchers.list must be false when cursor-acp bridge is disconnected")
	}
}

type cursorAssistantHubCall struct {
	Method    string
	Name      string
	SessionID string
	Assistant bool
	CallerCwd string
}

func setupCursorAssistantSocketNode(t *testing.T, allowSession func(sessionID string) bool) (*Node, string, func() []cursorAssistantHubCall) {
	t.Helper()
	base := shortTempDir(t)
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	n, _ := testNode(t)
	n.dir = filepath.Join(base, "p")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	n.home = home
	n.bin = os.Args[0]
	n.logger = log.New(io.Discard, "", 0)
	n.setCursorHistory(false)
	n.setCursorACP(true)
	n.cursor.assistantAuthorityReady.Store(true)

	sockPath := filepath.Join(n.dir, "node.sock")
	runtimeSock := filepath.Join(n.dir, "runtime.sock")

	var mu sync.Mutex
	var calls []cursorAssistantHubCall

	nodeEnd, hubEnd := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	hubPeer := rpc.New("h", hubEnd)
	hubPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "mcp.tools":
			var p struct {
				SessionID string `json:"session_id"`
				Assistant bool   `json:"assistant"`
				CallerCwd string `json:"caller_cwd"`
			}
			_ = json.Unmarshal(params, &p)
			mu.Lock()
			calls = append(calls, cursorAssistantHubCall{
				Method:    method,
				SessionID: p.SessionID,
				Assistant: p.Assistant,
				CallerCwd: p.CallerCwd,
			})
			mu.Unlock()

			// Mirrors assistant.Service.sessionMCPToolsVisible: only an authorized assistant
			// session receives assistant core eager tools (such as task_list) + deferred tools.
			if p.Assistant && allowSession(p.SessionID) {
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
							Name:         "ask_user",
							Description:  "Ask the user a question.",
							InputSchema:  json.RawMessage(`{"type":"object","properties":{"question":{"type":"string"}}}`),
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
			// Non-assistant / unauthorized callers fall back to ordinary agent tools (no task_list).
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
					{
						Name:         "todo_decisions",
						Description:  "Read decisions on this todo.",
						InputSchema:  json.RawMessage(`{"type":"object","properties":{}}`),
						DeferLoading: false,
					},
				},
			}, nil

		case "mcp.call":
			var p struct {
				Name      string `json:"name"`
				SessionID string `json:"session_id"`
				Assistant bool   `json:"assistant"`
				CallerCwd string `json:"caller_cwd"`
			}
			_ = json.Unmarshal(params, &p)
			mu.Lock()
			calls = append(calls, cursorAssistantHubCall{
				Method:    method,
				Name:      p.Name,
				SessionID: p.SessionID,
				Assistant: p.Assistant,
				CallerCwd: p.CallerCwd,
			})
			mu.Unlock()

			if p.Name == "task_list" {
				if !p.Assistant || !allowSession(p.SessionID) {
					return proto.TextResult("task_list denied: caller is not an authorized assistant session", true), nil
				}
				return proto.TextResult(`{"tasks":[{"id":"todo_cursor_1","title":"Verify Cursor assistant binding","phase":"working"}],"counts":{"open":1,"closed":0,"needs_you":0}}`, false), nil
			}
			return proto.TextResult("unexpected tool "+p.Name, true), nil

		case "interaction.create":
			yes := true
			return proto.Resolution{Allow: &yes}, nil

		default:
			return map[string]any{"ok": true}, nil
		}
	}
	go func() { _ = hubPeer.Serve(ctx, hubEnd) }()

	nodePeer := rpc.New("n", nodeEnd)
	nodePeer.OnRequest = n.handle
	go func() { _ = nodePeer.Serve(ctx, nodeEnd) }()
	n.peer = nodePeer

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		cancel()
		t.Fatalf("listen node.sock: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveSock(ctx, c)
		}
	}()

	rh, err := listenNodeTestRuntime(ctx, n, runtimeSock)
	if err != nil {
		cancel()
		_ = ln.Close()
		t.Fatalf("listenNodeTestRuntime: %v", err)
	}
	n.runtimes = rh.reg
	n.runtimeHost = rh
	rh.setCursorACPBridge(true)

	t.Cleanup(func() {
		rh.stopBridges()
		cancel()
		_ = ln.Close()
		_ = nodeEnd.Close()
		_ = hubEnd.Close()
		rh.waitDone()
	})

	pollCursorACPCondition(t, 5*time.Second, 15*time.Millisecond, func() bool {
		return n.runtimes.connected(cursor.ECursorACPRuntimeID)
	})

	snapshotCalls := func() []cursorAssistantHubCall {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
	return n, home, snapshotCalls
}

func assertMCPResultText(t *testing.T, raw any, wantSubstr string, wantErr bool) {
	t.Helper()
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("MCP call result = %#v, want object", raw)
	}
	gotErr, _ := m["isError"].(bool)
	if gotErr != wantErr {
		t.Fatalf("MCP call isError = %v, want %v (result=%#v)", gotErr, wantErr, m)
	}
	var texts []string
	if content, ok := m["content"].([]any); ok {
		for _, item := range content {
			if cm, ok := item.(map[string]any); ok {
				if txt, ok := cm["text"].(string); ok {
					texts = append(texts, txt)
				}
			}
		}
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, wantSubstr) {
		t.Fatalf("MCP call text = %q, want substring %q", joined, wantSubstr)
	}
}

func TestCursorACPAssistantBindingAndFailClosedRejection(t *testing.T) {
	t.Setenv("PERSONA_CURSOR_ACP", "")

	const wantAssistantSID = "700bc3fd-1c79-42e5-ac90-58d32b90a2a2"
	n, home, snapshotCalls := setupCursorAssistantSocketNode(t, func(sid string) bool {
		return sid == wantAssistantSID
	})

	if !n.cursorACPEnabled() || !n.cursorAssistantCapable() {
		t.Fatal("node should be cursor-assistant capable by default when cursor-acp bridge is connected")
	}

	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	workDir := filepath.Join(home, "assistant-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// --- Part 1: Bound assistant Cursor ACP session ---
	boundTrace := filepath.Join(home, "bound-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, "11111111-2222-4333-8444-555555555555", boundTrace, "", "", false)

	started, err := n.startCursorACPAssistant(context.Background(), wantAssistantSID, runtimeStartParams{
		Cwd:            workDir,
		Prompt:         "check tasks",
		PermissionMode: proto.ModeBypass,
	})
	if err != nil {
		t.Fatalf("startCursorACPAssistant: %v", err)
	}
	cursorSID := started.SessionID
	if !strings.HasPrefix(cursorSID, "cursor-cli-") {
		t.Fatalf("unexpected cursor session id %q", cursorSID)
	}

	waitCursorACPTrace(t, boundTrace, "session/new", 1)
	waitCursorACPTrace(t, boundTrace, "mcp_probe", 1)

	newEntry := findCursorACPTraceEntries(t, boundTrace, "session/new")[0]
	assertPersonaMCPServerEntry(t, newEntry, n.bin, n.dir, wantAssistantSID)
	if got := extractPersonaMCPEnv(t, newEntry)["PERSONA_ASSISTANT"]; got != "1" {
		t.Fatalf("session/new mcpServers env PERSONA_ASSISTANT = %q, want \"1\"", got)
	}
	if got, _ := newEntry["persona_assistant"].(string); got != "1" {
		t.Fatalf("cursor-agent child env PERSONA_ASSISTANT = %q, want \"1\"", got)
	}
	if got, _ := newEntry["persona_session_id"].(string); got != wantAssistantSID {
		t.Fatalf("cursor-agent child env PERSONA_SESSION_ID = %q, want %q", got, wantAssistantSID)
	}
	workerPID1 := int(newEntry["pid"].(float64))

	// Verify mcpAssistantOf authorizes descendants of workerPID1 as wantAssistantSID AND ignores forged session claims.
	gotSID, gotRT, ok := n.mcpAssistantOf(888801, nil, func(pid int) (int, error) {
		switch pid {
		case 888801:
			return workerPID1, nil
		case workerPID1:
			return os.Getpid(), nil
		default:
			return 1, nil
		}
	}, "forged-other-session-id")
	if !ok || gotSID != wantAssistantSID || gotRT != nil {
		t.Fatalf("mcpAssistantOf(bound descendant) = (%q, %v, %v), want (%q, nil, true)", gotSID, gotRT, ok, wantAssistantSID)
	}

	// Verify real `personad mcp` child spawned inside `session/new` received direct `task_list` in its snapshot
	// and succeeded calling `task_list` directly over node.sock with OS-verified lineage.
	probe1 := findCursorACPTraceEntries(t, boundTrace, "mcp_probe")[0]
	var advertised1 []string
	for _, rawName := range probe1["tools"].([]any) {
		advertised1 = append(advertised1, rawName.(string))
	}
	if !slices.Contains(advertised1, "task_list") {
		t.Fatalf("bound MCP tools snapshot = %v, want direct 'task_list'", advertised1)
	}
	if slices.Contains(advertised1, "todo_create") {
		t.Fatalf("bound MCP tools snapshot = %v, deferred 'todo_create' should remain folded behind persona_tool_call", advertised1)
	}
	if !slices.Contains(advertised1, "persona_tools_search") || !slices.Contains(advertised1, "persona_tool_call") {
		t.Fatalf("bound MCP tools snapshot = %v, want fold meta-tools", advertised1)
	}
	assertMCPResultText(t, probe1["direct_call"], "Verify Cursor assistant binding", false)

	// Verify hub observed assistant=true, session_id=wantAssistantSID, caller_cwd=workDir.
	var sawBoundCall bool
	for _, c := range snapshotCalls() {
		if c.Method == "mcp.call" && c.Name == "task_list" && c.Assistant && c.SessionID == wantAssistantSID {
			sawBoundCall = true
			if c.CallerCwd != workDir {
				t.Fatalf("bound mcp.call caller_cwd = %q, want %q", c.CallerCwd, workDir)
			}
		}
	}
	if !sawBoundCall {
		t.Fatalf("hub did not record authorized assistant task_list mcp.call: %+v", snapshotCalls())
	}

	// --- Part 2: Unbound ordinary Cursor ACP session spoofing PERSONA_ASSISTANT=1 + real assistant SID ---
	spoofTrace := filepath.Join(home, "spoof-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, "22222222-3333-4444-8555-666666666666", spoofTrace, "1", wantAssistantSID, false)

	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"prompt":   "ordinary work session",
	}); err != nil {
		t.Fatalf("ordinary session.start: %v", err)
	}
	waitCursorACPTrace(t, spoofTrace, "session/new", 1)
	waitCursorACPTrace(t, spoofTrace, "mcp_probe", 1)

	unboundEntry := findCursorACPTraceEntries(t, spoofTrace, "session/new")[0]
	if got := extractPersonaMCPEnv(t, unboundEntry)["PERSONA_ASSISTANT"]; got != "" {
		t.Fatalf("ordinary session mcpServers leaked PERSONA_ASSISTANT = %q, want empty", got)
	}
	unboundWorkerPID := int(unboundEntry["pid"].(float64))

	// mcpAssistantOf MUST reject the unbound worker's lineage even when Cursor ACP assistant mode is active.
	if sID, rt, authOK := n.mcpAssistantOf(888802, nil, func(pid int) (int, error) {
		switch pid {
		case 888802:
			return unboundWorkerPID, nil
		case unboundWorkerPID:
			return os.Getpid(), nil
		default:
			return 1, nil
		}
	}, wantAssistantSID); authOK || sID != "" || rt != nil {
		t.Fatalf("mcpAssistantOf(unbound spoofing worker) = (%q, %v, %v), want (\"\", nil, false)", sID, rt, authOK)
	}

	spoofProbe := findCursorACPTraceEntries(t, spoofTrace, "mcp_probe")[0]
	var spoofTools []string
	for _, rawName := range spoofProbe["tools"].([]any) {
		spoofTools = append(spoofTools, rawName.(string))
	}
	if slices.Contains(spoofTools, "task_list") {
		t.Fatalf("unbound spoofing MCP tools snapshot leaked 'task_list': %v", spoofTools)
	}
	assertMCPResultText(t, spoofProbe["direct_call"], "denied", true)
	assertMCPResultText(t, spoofProbe["folded_call"], "not in this session's permitted folding set", true)

	// --- Part 3: Closing the bound session immediately revokes root PID; session/load re-binds new worker PID ---
	useFakeCursorAssistant(t, cursorHome, "11111111-2222-4333-8444-555555555555", boundTrace, "", "", false)
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": cursorSID}); err != nil {
		t.Fatalf("session.close(bound): %v", err)
	}
	if sID, rt, authOK := n.mcpAssistantOf(888801, nil, func(pid int) (int, error) {
		switch pid {
		case 888801:
			return workerPID1, nil
		case workerPID1:
			return os.Getpid(), nil
		default:
			return 1, nil
		}
	}, wantAssistantSID); authOK || sID != "" || rt != nil {
		t.Fatalf("closed bound workerPID1 remained authorized: (%q, %v, %v)", sID, rt, authOK)
	}

	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": cursorSID,
		"text":       "resume bound assistant",
	}); err != nil {
		t.Fatalf("session.send(resume bound): %v", err)
	}
	waitCursorACPTrace(t, boundTrace, "session/load", 1)
	waitCursorACPTrace(t, boundTrace, "mcp_probe", 2)

	loadEntry := findCursorACPTraceEntries(t, boundTrace, "session/load")[0]
	assertPersonaMCPServerEntry(t, loadEntry, n.bin, n.dir, wantAssistantSID)
	if got := extractPersonaMCPEnv(t, loadEntry)["PERSONA_ASSISTANT"]; got != "1" {
		t.Fatalf("session/load mcpServers env PERSONA_ASSISTANT = %q, want \"1\"", got)
	}
	workerPID2 := int(loadEntry["pid"].(float64))
	if workerPID2 <= 1 || workerPID2 == workerPID1 {
		t.Fatalf("unexpected resumed workerPID2=%d (workerPID1=%d)", workerPID2, workerPID1)
	}
	if sID, _, authOK := n.mcpAssistantOf(888803, nil, func(pid int) (int, error) {
		switch pid {
		case 888803:
			return workerPID2, nil
		case workerPID2:
			return os.Getpid(), nil
		default:
			return 1, nil
		}
	}, "forged-sid-after-load"); !authOK || sID != wantAssistantSID {
		t.Fatalf("mcpAssistantOf(resumed workerPID2) = (%q, %v), want (%q, true)", sID, authOK, wantAssistantSID)
	}
	probe2 := findCursorACPTraceEntries(t, boundTrace, "mcp_probe")[1]
	assertMCPResultText(t, probe2["direct_call"], "Verify Cursor assistant binding", false)
}

// TestCursorACPAssistantSendRouteAndWorkspace exercises the production `assistant.prepare` +
// `assistant.send` route end-to-end when the cursor-acp bridge is enabled and connected:
//   - capability advertisement on launchers (`Assistant: true` only when ACP is enabled + connected)
//   - assistant space cwd (`~/.persona/assistant`), CLAUDE.md/AGENTS.md/skills preparation
//   - pending startup root PID binding (`cursor-asst-*`) promoted to authoritative `cursor-cli-<uuid>`
//   - multi-turn resume, `session.close` revocation, cold resume `session/load` rebind
//   - fail-closed rejection of guest, inbox, and hijacking ordinary Cursor sessions
func TestCursorACPAssistantSendRouteAndWorkspace(t *testing.T) {
	t.Setenv("PERSONA_CURSOR_ACP", "")

	const fixedUUID = "33333333-4444-4555-8666-777777777777"
	const expectedSID = cursor.ECursorIDPrefix + fixedUUID

	n, home, snapshotCalls := setupCursorAssistantSocketNode(t, func(sid string) bool {
		return sid == expectedSID || strings.HasPrefix(sid, cursorAssistantPendingPrefix)
	})
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	// 1. Default (unconfigured) advertises Assistant=true when bridge is connected; cursor_acp master switch disables it.
	caps := n.withCursorAssistantCap([]proto.Launcher{{Name: "cursor", Agent: "cursor", Source: "zshrc"}})
	if !caps[0].Assistant {
		t.Fatal("withCursorAssistantCap should advertise Assistant=true by default when bridge connected")
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_acp": false}); err != nil {
		t.Fatalf("node.configure cursor_acp=false: %v", err)
	}
	if n.withCursorAssistantCap([]proto.Launcher{{Name: "cursor", Agent: "cursor", Source: "zshrc"}})[0].Assistant {
		t.Fatal("withCursorAssistantCap advertised Assistant=true after cursor_acp=false")
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_acp": true}); err != nil {
		t.Fatalf("node.configure cursor_acp=true: %v", err)
	}
	if !n.withCursorAssistantCap([]proto.Launcher{{Name: "cursor", Agent: "cursor", Source: "zshrc"}})[0].Assistant {
		t.Fatal("withCursorAssistantCap should advertise Assistant=true after cursor_acp=true")
	}
	// Emergency ACP env kill-switch overrides node.configure.
	t.Setenv("PERSONA_CURSOR_ACP", "0")
	if n.cursorACPEnabled() || n.withCursorAssistantCap([]proto.Launcher{{Name: "cursor", Agent: "cursor", Source: "zshrc"}})[0].Assistant {
		t.Fatal("PERSONA_CURSOR_ACP=0 must override node.configure to disable cursor assistant")
	}
	t.Setenv("PERSONA_CURSOR_ACP", "")

	// 2. Prepare the node's assistant space (assistant.prepare -> ~/.persona/assistant or <PERSONA_HOME>/assistant).
	assistantDir := n.assistantDirOf(".persona/assistant")
	if _, err := nodeCall(t, n, "assistant.prepare", map[string]any{
		"dir":       ".persona/assistant",
		"claude_md": "# Persona Assistant Instructions\nAlways use Persona tools.",
		"non_claude_instructions": map[string]any{
			"full": "# Persona Assistant Non-Claude Instructions\nAlways use Persona tools.",
		},
	}); err != nil {
		t.Fatalf("assistant.prepare: %v", err)
	}
	for _, f := range []string{"CLAUDE.md", "AGENTS.md"} {
		if _, err := os.Stat(filepath.Join(assistantDir, f)); err != nil {
			t.Fatalf("expected %s in assistant workspace %s: %v", f, assistantDir, err)
		}
	}

	traceFile := filepath.Join(home, "route-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, fixedUUID, traceFile, "", "", true)

	// 3. Call real assistant.send with launcher="cursor" and empty cwd (must default to ~/.persona/assistant).
	rawRes, err := nodeCall(t, n, "assistant.send", map[string]any{
		"launcher": "cursor",
		"text":     "check my open tasks",
		"is_main":  true,
	})
	if err != nil {
		t.Fatalf("assistant.send(cursor): %v", err)
	}
	var resMap struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(rawRes, &resMap); err != nil {
		t.Fatalf("decode assistant.send reply: %v", err)
	}
	gotSID := resMap.SessionID
	if gotSID != expectedSID {
		t.Fatalf("assistant.send returned session_id = %q, want %q", gotSID, expectedSID)
	}

	waitCursorACPTrace(t, traceFile, "session/new", 1)
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)
	waitCursorACPTrace(t, traceFile, "mcp_probe", 2)

	// Verify session/new ran in ~/.persona/assistant with pending startup binding AND .agents/skills synced.
	newEntry := findCursorACPTraceEntries(t, traceFile, "session/new")[0]
	if gotCwd, _ := newEntry["cwd"].(string); gotCwd != assistantDir {
		t.Fatalf("session/new cwd = %q, want assistant workspace %q", gotCwd, assistantDir)
	}
	if got := extractPersonaMCPEnv(t, newEntry)["PERSONA_ASSISTANT"]; got != "1" {
		t.Fatalf("session/new mcpServers PERSONA_ASSISTANT = %q, want \"1\"", got)
	}
	if got := extractPersonaMCPEnv(t, newEntry)["PERSONA_SESSION_ID"]; !strings.HasPrefix(got, cursorAssistantPendingPrefix) {
		t.Fatalf("session/new mcpServers PERSONA_SESSION_ID = %q, want %q prefix", got, cursorAssistantPendingPrefix)
	}
	if _, err := os.Stat(filepath.Join(assistantDir, ".agents", "skills")); err != nil {
		t.Fatalf("expected .agents/skills synced in %s: %v", assistantDir, err)
	}

	// Verify state persisted RuntimeAssistant=true, Launcher="cursor", Cwd=assistantDir, IsMain=true.
	st, ok := n.state.get(gotSID)
	if !ok || !st.RuntimeAssistant || st.Launcher != cursorAgent || st.Cwd != assistantDir || !st.IsMain {
		t.Fatalf("persisted sessionState = (%+v, %v), want RuntimeAssistant=true Launcher=cursor Cwd=%s IsMain=true", st, ok, assistantDir)
	}
	if !n.runtimeAssistant(gotSID) {
		t.Fatalf("n.runtimeAssistant(%q) = false, want true", gotSID)
	}

	// Verify root PID was atomically promoted from pendingKey -> cursor-cli-<uuid> before session/prompt!
	workerPID1 := int(newEntry["pid"].(float64))
	if authSID, _, authOK := n.mcpAssistantOf(777001, nil, func(pid int) (int, error) {
		if pid == 777001 {
			return workerPID1, nil
		}
		if pid == workerPID1 {
			return os.Getpid(), nil
		}
		return 1, nil
	}, "forged-sid"); !authOK || authSID != expectedSID {
		t.Fatalf("mcpAssistantOf after promotion = (%q, %v), want (%q, true)", authSID, authOK, expectedSID)
	}

	// Verify hub received BOTH startup mcp.tools (with caller_cwd=assistantDir) AND promoted mcp.call(session_id=expectedSID).
	var sawStartupTools, sawPromotedCall bool
	for _, c := range snapshotCalls() {
		if c.Method == "mcp.tools" && c.Assistant && strings.HasPrefix(c.SessionID, cursorAssistantPendingPrefix) && c.CallerCwd == assistantDir {
			sawStartupTools = true
		}
		if c.Method == "mcp.call" && c.Name == "task_list" && c.Assistant && c.SessionID == expectedSID && c.CallerCwd == assistantDir {
			sawPromotedCall = true
		}
	}
	if !sawStartupTools {
		t.Fatalf("expected startup mcp.tools with pending key and caller_cwd=%s; calls=%+v", assistantDir, snapshotCalls())
	}
	if !sawPromotedCall {
		t.Fatalf("expected promoted mcp.call(task_list) with session_id=%s and caller_cwd=%s; calls=%+v", expectedSID, assistantDir, snapshotCalls())
	}

	// 4. Multi-turn follow-up via assistant.send (even if caller asks launcher="claude", assistantResumeLauncher keeps it on Cursor).
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": gotSID,
		"launcher":   "claude",
		"text":       "second turn follow-up",
		"is_main":    true,
	}); err != nil {
		t.Fatalf("assistant.send follow-up: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 2)

	// 5. session.close on the Cursor runtime-assistant session must stop the worker and unbind its root PID.
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": gotSID}); err != nil {
		t.Fatalf("session.close(%s): %v", gotSID, err)
	}
	if authSID, _, authOK := n.mcpAssistantOf(777001, nil, func(pid int) (int, error) {
		if pid == 777001 {
			return workerPID1, nil
		}
		if pid == workerPID1 {
			return os.Getpid(), nil
		}
		return 1, nil
	}, expectedSID); authOK || authSID != "" {
		t.Fatalf("closed Cursor assistant workerPID1 remained authorized: (%q, %v)", authSID, authOK)
	}

	// 6. Cold resume via assistant.send after close triggers session/load and re-binds the NEW worker PID.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": gotSID,
		"text":       "third turn after close",
		"is_main":    true,
	}); err != nil {
		t.Fatalf("assistant.send after close: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/load", 1)
	loadEntry := findCursorACPTraceEntries(t, traceFile, "session/load")[0]
	workerPID2 := int(loadEntry["pid"].(float64))
	if workerPID2 <= 1 || workerPID2 == workerPID1 {
		t.Fatalf("unexpected cold-resumed workerPID2=%d (workerPID1=%d)", workerPID2, workerPID1)
	}
	if authSID, _, authOK := n.mcpAssistantOf(777002, nil, func(pid int) (int, error) {
		if pid == 777002 {
			return workerPID2, nil
		}
		if pid == workerPID2 {
			return os.Getpid(), nil
		}
		return 1, nil
	}, "forged-cold-resume"); !authOK || authSID != expectedSID {
		t.Fatalf("mcpAssistantOf(cold-resumed workerPID2) = (%q, %v), want (%q, true)", authSID, authOK, expectedSID)
	}

	// 7. Fail-closed boundaries on assistant.send:
	// (a) Guest session with launcher="cursor" must be refused.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"launcher": "cursor",
		"text":     "guest probe",
		"guest":    map[string]any{"tools": []string{"kb_search"}},
	}); err == nil {
		t.Fatal("assistant.send(cursor, guest) succeeded, want fail-closed error")
	}
	// (b) Inbox origin with launcher="cursor" must be refused.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"launcher":     "cursor",
		"text":         "inbox probe",
		"origin":       originInbox,
		"origin_known": true,
	}); err == nil {
		t.Fatal("assistant.send(cursor, inbox) succeeded, want fail-closed error")
	}
	// (c) Ordinary Cursor work session cannot be escalated/hijacked via assistant.send.
	workTrace := filepath.Join(home, "ordinary-work.jsonl")
	const ordinaryUUID = "44444444-5555-4666-8777-888888888888"
	useFakeCursorAssistant(t, cursorHome, ordinaryUUID, workTrace, "", "", false)
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      home,
		"launcher": "cursor",
		"prompt":   "ordinary coding task",
	}); err != nil {
		t.Fatalf("ordinary session.start: %v", err)
	}
	waitCursorACPTrace(t, workTrace, "session/new", 1)
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": cursor.ECursorIDPrefix + ordinaryUUID,
		"launcher":   "cursor",
		"text":       "attempt hijack",
	}); err == nil {
		t.Fatal("assistant.send targeting ordinary Cursor work session succeeded, want fail-closed refusal")
	}
}

func extractPersonaMCPEnv(t *testing.T, entry map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	servers, _ := entry["mcpServers"].([]any)
	for _, raw := range servers {
		m, _ := raw.(map[string]any)
		if m["name"] != "persona" {
			continue
		}
		if envList, ok := m["env"].([]any); ok {
			for _, item := range envList {
				em, _ := item.(map[string]any)
				k, _ := em["name"].(string)
				v, _ := em["value"].(string)
				if k != "" {
					out[k] = v
				}
			}
		}
	}
	return out
}

func cmpOrString(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// TestCursorACPAssistantRealLiveRouteTaskList exercises the real `node.configure` +
// `assistant.prepare` + `assistant.send` route with a real `cursor-agent acp` subprocess
// against a temporary PERSONA_HOME (never ~/.persona) and a compiled `personad` binary.
//
// Run with:
//
//	env -u PERSONA_ASSISTANT -u JARVIS_ASSISTANT -u PERSONA_SESSION_ID -u PERSONA_HOME \
//	  PERSONA_REAL_CURSOR_ACP=1 go test -v -count=1 -run TestCursorACPAssistantRealLiveRouteTaskList ./internal/node
func TestCursorACPAssistantRealLiveRouteTaskList(t *testing.T) {
	if os.Getenv("PERSONA_REAL_CURSOR_ACP") != "1" {
		t.Skip("set PERSONA_REAL_CURSOR_ACP=1 to run live end-to-end verification against real cursor-agent acp")
	}
	if _, err := exec.LookPath("cursor-agent"); err != nil {
		t.Skipf("cursor-agent not installed: %v", err)
	}

	t.Setenv("PERSONA_CURSOR_ACP", "")

	u, err := user.Current()
	if err != nil || u.HomeDir == "" {
		t.Skipf("cannot determine real OS user home for cursor-agent auth: %v", err)
	}
	realHome := u.HomeDir
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(realHome, ".cursor"))
	origCmd := cursor.ECursorACPCommand // the production factory; the bridge reads its own copy, overridden below
	restore1 := setCursorACPCommandForTest(func(ctx context.Context, model string) (*exec.Cmd, error) {
		cmd, err := origCmd(ctx, model)
		if err != nil {
			return nil, err
		}
		var filtered []string
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			if k == "HOME" || k == "XDG_CONFIG_HOME" {
				continue
			}
			filtered = append(filtered, kv)
		}
		cmd.Env = append(filtered,
			"HOME="+realHome,
			"XDG_CONFIG_HOME="+filepath.Join(realHome, ".config"),
		)
		return cmd, nil
	})
	t.Cleanup(restore1)
	storeDir := filepath.Join(realHome, ".cursor", "chats")
	before := map[string]struct{}{}
	if dirs, err := os.ReadDir(storeDir); err == nil {
		for _, ws := range dirs {
			if !ws.IsDir() {
				continue
			}
			if sub, err := os.ReadDir(filepath.Join(storeDir, ws.Name())); err == nil {
				for _, s := range sub {
					before[filepath.Join(ws.Name(), s.Name())] = struct{}{}
				}
			}
		}
	}
	t.Cleanup(func() {
		dirs, err := os.ReadDir(storeDir)
		if err != nil {
			return
		}
		for _, ws := range dirs {
			if !ws.IsDir() {
				continue
			}
			wsPath := filepath.Join(storeDir, ws.Name())
			sub, err := os.ReadDir(wsPath)
			if err != nil {
				continue
			}
			for _, s := range sub {
				key := filepath.Join(ws.Name(), s.Name())
				if _, existed := before[key]; !existed {
					_ = os.RemoveAll(filepath.Join(wsPath, s.Name()))
				}
			}
		}
	})

	n, tempHome, snapshotCalls := setupCursorAssistantSocketNode(t, func(sid string) bool {
		return strings.HasPrefix(sid, cursor.ECursorIDPrefix) || strings.HasPrefix(sid, cursorAssistantPendingPrefix)
	})

	// Prepare isolated assistant space (<PERSONA_HOME>/assistant).
	assistantDir := n.assistantDirOf(".persona/assistant")
	if _, err := nodeCall(t, n, "assistant.prepare", map[string]any{
		"dir":       ".persona/assistant",
		"claude_md": "# Persona Assistant\nUse Persona MCP tools directly.",
		"non_claude_instructions": map[string]any{
			"full": "# Persona Assistant\nUse Persona MCP tools directly.",
		},
	}); err != nil {
		t.Fatalf("assistant.prepare: %v", err)
	}

	personadBin := filepath.Join(tempHome, "personad")
	buildCmd := exec.Command("go", "build", "-o", personadBin, "./cmd/personad")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build personad: %v\n%s", err, string(out))
	}
	n.bin = personadBin

	t.Logf("isolated temp PERSONA_HOME=%s assistantDir=%s", n.dir, assistantDir)

	prompt := "Call the direct Persona MCP tool named `task_list` once with empty arguments `{}` (do NOT use `persona_tool_call` or shell commands). " +
		"Reply with one line: `TASK_COUNT=<open> FIRST=<title>`."

	rawRes, err := nodeCallWithTimeout(t, n, "assistant.send", map[string]any{
		"launcher":        "cursor",
		"text":            prompt,
		"permission_mode": proto.ModeBypass,
		"is_main":         true,
	}, 120*time.Second)
	if err != nil {
		t.Fatalf("real cursor-agent assistant.send failed: %v", err)
	}
	var resMap struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(rawRes, &resMap); err != nil {
		t.Fatalf("decode assistant.send reply: %v", err)
	}
	cursorSID := resMap.SessionID
	if !strings.HasPrefix(cursorSID, cursor.ECursorIDPrefix) {
		t.Fatalf("unexpected cursorSID=%q", cursorSID)
	}
	if uuid, ok := cursor.ECursorACPUUIDFromID(cursorSID); ok {
		t.Cleanup(func() {
			_, _ = nodeCall(t, n, "session.close", map[string]any{"session_id": cursorSID})
			_ = os.RemoveAll(filepath.Join(cursor.ECursorACPSessionsRoot(realHome), uuid))
		})
	}

	var matchedTools, matchedCall *cursorAssistantHubCall
	pollCursorACPCondition(t, 90*time.Second, 500*time.Millisecond, func() bool {
		for _, c := range snapshotCalls() {
			cCopy := c
			if c.Method == "mcp.tools" && c.Assistant && c.CallerCwd == assistantDir {
				matchedTools = &cCopy
			}
			if c.Method == "mcp.call" && c.Name == "task_list" && c.Assistant && c.SessionID == cursorSID && c.CallerCwd == assistantDir {
				matchedCall = &cCopy
			}
		}
		return matchedTools != nil && matchedCall != nil
	})
	t.Logf("E2E_VERIFIED cursor_sid=%s mcp.tools=(assistant=%v sid=%s cwd=%s) mcp.call=(tool=%s assistant=%v sid=%s cwd=%s)",
		cursorSID, matchedTools.Assistant, matchedTools.SessionID, matchedTools.CallerCwd,
		matchedCall.Name, matchedCall.Assistant, matchedCall.SessionID, matchedCall.CallerCwd)
	if matchedCall.CallerCwd != assistantDir {
		t.Fatalf("mcp.call caller_cwd = %q, want %q", matchedCall.CallerCwd, assistantDir)
	}
}

func nodeCallWithTimeout(t *testing.T, n *Node, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	t.Helper()
	raw, _ := json.Marshal(params)
	if method == "assistant.send" || method == "session.send" {
		var p map[string]any
		if json.Unmarshal(raw, &p) == nil && p["session_id"] != "" && p["session_id"] != nil {
			if _, set := p["origin_known"]; !set {
				p["origin_known"] = true
				raw, _ = json.Marshal(p)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := n.handle(ctx, method, raw)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(res)
	return b, nil
}

func TestCursorAssistantSwitchNewConversationRefusal(t *testing.T) {
	home := shortTempDir(t)
	n, _ := testNode(t)
	n.home = home
	n.logger = log.New(io.Discard, "", 0)
	const existingID = "11111111-2222-4333-8444-555555555555"

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		ctx := i18n.With(context.Background(), lang)
		_, err := n.assistantSend(ctx, existingID, home, cursorAgent, "hello", nil, proto.ModeDefault, "", modelExecution{OriginKnown: true})
		var re *rpc.Error
		if !errors.As(err, &re) {
			t.Fatalf("%s: assistantSend err = %T (%v), want *rpc.Error", lang, err, err)
		}
		if re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("%s: code = %q, want %q", lang, re.Code, proto.CodeLauncherIncompatible)
		}
		var data map[string]any
		if err := json.Unmarshal(re.Data, &data); err != nil {
			t.Fatalf("%s: unmarshal refusal data: %v", lang, err)
		}
		if data["reason"] != "assistant_agent_switch_new_conversation" || data["delivered"] != deliveredNone {
			t.Fatalf("%s: refusal data = %v, want reason=assistant_agent_switch_new_conversation delivered=%s", lang, data, deliveredNone)
		}
		want := i18n.T(lang, "rpc-errors.assistant_agent_switch_new_conversation")
		if want == "" || want == "rpc-errors.assistant_agent_switch_new_conversation" || re.Message != want {
			t.Fatalf("%s: message = %q, want %q", lang, re.Message, want)
		}
	}
}

func TestCursorACPAssistantFirstMessageIsVerbatimWithoutAutomaticCommands(t *testing.T) {
	t.Setenv("PERSONA_CURSOR_ACP", "")

	const fixedUUID = "c0ffee11-2222-4333-8444-555555555555"
	const expectedSID = cursor.ECursorIDPrefix + fixedUUID

	n, home, _ := setupCursorAssistantSocketNode(t, func(sid string) bool {
		return sid == expectedSID || strings.HasPrefix(sid, cursorAssistantPendingPrefix)
	})
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	cwd := n.assistantDirOf(".persona/assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(home, "cursor-verbatim-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, fixedUUID, traceFile, "", "", false)

	const first = "Check this provider's usage source.\nKeep the original configuration."
	raw, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": cursorAgent, "cwd": cwd, "text": first})
	if err != nil {
		t.Fatal(err)
	}
	var startRes struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatal(err)
	}
	id := startRes.SessionID
	if id != expectedSID {
		t.Fatalf("assistant.send session_id = %q, want %q", id, expectedSID)
	}
	waitCursorACPTrace(t, traceFile, "session/new", 1)
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)

	// Cursor ACP transport has no compact-before-send implementation, even if a caller asks for it.
	if compactable, why := n.compactableRuntime(id); compactable {
		t.Fatalf("unexpected automatic compaction support: %s", why)
	}

	// Mark the Cursor ACP session row nearly full so session.send(..., compact_if_full=true)
	// exercises the same context-pressure path as agy/dsh.
	h := n.cursorACPRuntime()
	if h == nil {
		t.Fatal("cursor-acp runtime is not connected")
	}
	waitFor(t, "cursor-acp session row listed", func() bool {
		_, _, ok := n.runtimes.rowOf(id)
		return ok
	})
	h.mu.Lock()
	for i := range h.sessions {
		if h.sessions[i].SessionID == id {
			h.sessions[i].ContextTokens = 190000
			h.sessions[i].ContextWindow = 200000
			h.sessions[i].Rev++
		}
	}
	h.mu.Unlock()
	waitFor(t, "nearly full cursor-acp runtime row", func() bool {
		got, _, ok := n.runtimes.rowOf(id)
		return ok && proto.ContextNearlyFull(int(got.ContextTokens), int(got.ContextWindow))
	})

	const next = "Continue with the same request."
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": id, "text": next, "compact_if_full": true}); err != nil {
		t.Fatal(err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 2)

	news := findCursorACPTraceEntries(t, traceFile, "session/new")
	if len(news) != 1 {
		t.Fatalf("session/new count = %d, want 1", len(news))
	}
	prompts := findCursorACPTraceEntries(t, traceFile, "session/prompt")
	if len(prompts) != 2 {
		t.Fatalf("unexpected command or duplicate send: got %d prompts (%+v)", len(prompts), prompts)
	}
	// prompt[0] carries Node's <persona-context>...</persona-context> prefix (via sendParams["context"])
	// followed by the verbatim user message; prompt[1] is a plain session.send with no context prefix.
	gotFirst, _ := prompts[0]["text"].(string)
	if strings.Contains(gotFirst, "/compact") {
		t.Fatalf("prompt[0] unexpectedly contained /compact: %q", gotFirst)
	}
	userFirst := gotFirst
	if strings.HasPrefix(userFirst, "<persona-context>") {
		if _, after, ok := strings.Cut(userFirst, "</persona-context>\n\n"); ok {
			userFirst = after
		}
	}
	if userFirst != first {
		t.Fatalf("prompt[0] user message changed: %q, want %q", userFirst, first)
	}
	gotNext, _ := prompts[1]["text"].(string)
	if gotNext != next || strings.Contains(gotNext, "/compact") {
		t.Fatalf("prompt[1] changed: %q, want %q", gotNext, next)
	}
}
