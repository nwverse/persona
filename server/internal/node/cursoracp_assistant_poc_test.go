package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestCursorACPAssistantPoCHelperProcess acts as a deterministic fake `cursor-agent acp`
// worker that spawns the injected `personad mcp` subprocess DURING `session/new` / `session/load`
// (matching real cursor-agent startup timing) and exercises MCP `tools/list` and `tools/call`.
func TestCursorACPAssistantPoCHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FAKE_CURSOR_ASSISTANT_POC") != "1" {
		return
	}
	defer os.Exit(0)

	traceFile := os.Getenv("FAKE_CURSOR_ACP_TRACE")
	fixedUUID := cmpOrString(os.Getenv("FAKE_CURSOR_ACP_UUID"), "bbbbbbbb-2222-4333-8444-555555555555")
	forceSpoofAsst := os.Getenv("FAKE_CURSOR_FORCE_SPOOF_ASSISTANT")
	forceSpoofSID := os.Getenv("FAKE_CURSOR_FORCE_SPOOF_SID")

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
			"clientInfo":      map[string]any{"name": "cursor-poc-probe", "version": "1.0"},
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
			appendCursorACPTrace(traceFile, map[string]any{
				"event":              "session/new",
				"pid":                os.Getpid(),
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
			appendCursorACPTrace(traceFile, map[string]any{
				"event":              "session/load",
				"pid":                os.Getpid(),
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

func useFakeCursorAssistantPoC(t *testing.T, cursorHome, uuid, traceFile, forceSpoofAsst, forceSpoofSID string) {
	t.Helper()
	restore0 := setCursorACPCommandForTest(func(ctx context.Context, model string) (*exec.Cmd, error) {
		args := []string{"-test.run=^TestCursorACPAssistantPoCHelperProcess$", "--"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, "acp")
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		cmd.Env = append(os.Environ(),
			"GO_WANT_FAKE_CURSOR_ASSISTANT_POC=1",
			"FAKE_CURSOR_ACP_UUID="+uuid,
			"FAKE_CURSOR_ACP_TRACE="+traceFile,
			"FAKE_CURSOR_FORCE_SPOOF_ASSISTANT="+forceSpoofAsst,
			"FAKE_CURSOR_FORCE_SPOOF_SID="+forceSpoofSID,
			"PERSONA_CURSOR_HOME="+cursorHome,
		)
		return cmd, nil
	})
	t.Cleanup(restore0)
}

func TestCursorACPAssistantPoCDisabledByDefault(t *testing.T) {
	t.Setenv(cursorAssistantPoCEnv, "")
	t.Setenv(cursorAssistantPoCSessionEnv, "")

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

	if n.cursorAssistantPoCActive() {
		t.Fatal("cursorAssistantPoCActive() = true by default, want false")
	}

	// 1. Node-side PoC entrypoint must fail closed when the gate is off.
	if _, err := n.startCursorACPAssistantPoC(context.Background(), "700bc3fd-1c79-42e5-ac90-58d32b90a2a2", runtimeStartParams{Cwd: workDir}); !errors.Is(err, errCursorAssistantPoCDisabled) {
		t.Fatalf("startCursorACPAssistantPoC err = %v, want %v", err, errCursorAssistantPoCDisabled)
	}

	// 2. Direct bridge request carrying assistant_session_id must also fail closed when the gate is off.
	rh.cursorACP().mu.Lock()
	bridge := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	if bridge == nil {
		t.Fatal("cursorACPBridge not active")
	}
	rawParams, _ := json.Marshal(map[string]any{
		"cwd":                  workDir,
		"assistant_session_id": "700bc3fd-1c79-42e5-ac90-58d32b90a2a2",
	})
	if _, err := bridge.HandleStartForTest(context.Background(), rawParams); err == nil || !strings.Contains(err.Error(), errCursorAssistantPoCDisabled.Error()) {
		t.Fatalf("bridge.handleStart with assistant_session_id when disabled = %v, want disabled error", err)
	}

	// 3. Normal Cursor ACP start does not inject PERSONA_ASSISTANT and is denied by mcpAssistantOf.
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
}

type pocHubRecordedCall struct {
	Method    string
	Name      string
	SessionID string
	Assistant bool
	CallerCwd string
}

func setupCursorAssistantPoCSocketNode(t *testing.T, wantAssistantSID string) (*Node, string, func() []pocHubRecordedCall) {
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

	sockPath := filepath.Join(n.dir, "node.sock")
	runtimeSock := filepath.Join(n.dir, "runtime.sock")

	var mu sync.Mutex
	var calls []pocHubRecordedCall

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
			calls = append(calls, pocHubRecordedCall{
				Method:    method,
				SessionID: p.SessionID,
				Assistant: p.Assistant,
				CallerCwd: p.CallerCwd,
			})
			mu.Unlock()

			// Mirrors assistant.Service.sessionMCPToolsVisible: only an authorized assistant
			// session receives assistant core eager tools (such as task_list) + deferred tools.
			if p.Assistant && p.SessionID == wantAssistantSID {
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
			calls = append(calls, pocHubRecordedCall{
				Method:    method,
				Name:      p.Name,
				SessionID: p.SessionID,
				Assistant: p.Assistant,
				CallerCwd: p.CallerCwd,
			})
			mu.Unlock()

			if p.Name == "task_list" {
				if !p.Assistant || p.SessionID != wantAssistantSID {
					return proto.TextResult("task_list denied: caller is not an authorized assistant session", true), nil
				}
				return proto.TextResult(`{"tasks":[{"id":"todo_poc_1","title":"Verify Cursor assistant binding","phase":"working"}],"counts":{"open":1,"closed":0,"needs_you":0}}`, false), nil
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

	snapshotCalls := func() []pocHubRecordedCall {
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

func TestCursorACPAssistantPoCBindingAndFailClosedRejection(t *testing.T) {
	t.Setenv(cursorAssistantPoCEnv, "1")
	t.Setenv(cursorAssistantPoCSessionEnv, "")

	const wantAssistantSID = "700bc3fd-1c79-42e5-ac90-58d32b90a2a2"
	n, home, snapshotCalls := setupCursorAssistantPoCSocketNode(t, wantAssistantSID)

	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	workDir := filepath.Join(home, "assistant-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// --- Part 1: Bound PoC assistant Cursor ACP session ---
	boundTrace := filepath.Join(home, "bound-trace.jsonl")
	useFakeCursorAssistantPoC(t, cursorHome, "11111111-2222-4333-8444-555555555555", boundTrace, "", "")

	started, err := n.startCursorACPAssistantPoC(context.Background(), wantAssistantSID, runtimeStartParams{
		Cwd:            workDir,
		Prompt:         "check tasks",
		PermissionMode: proto.ModeBypass,
	})
	if err != nil {
		t.Fatalf("startCursorACPAssistantPoC: %v", err)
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
	useFakeCursorAssistantPoC(t, cursorHome, "22222222-3333-4444-8555-666666666666", spoofTrace, "1", wantAssistantSID)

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

	// mcpAssistantOf MUST reject the unbound worker's lineage even when PoC env is enabled and another session is bound.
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

	// Real `personad mcp` child with forged PERSONA_ASSISTANT=1 + PERSONA_SESSION_ID=wantAssistantSID:
	// 1) Snapshot must NOT contain direct `task_list` (downgraded to ordinary agent tools).
	// 2) Direct `task_list` call fails closed.
	// 3) Folded `persona_tool_call(name="task_list")` fails closed with "not in this session's permitted folding set".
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
	useFakeCursorAssistantPoC(t, cursorHome, "11111111-2222-4333-8444-555555555555", boundTrace, "", "")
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

// TestCursorACPAssistantPoCRealLiveTaskList exercises a real `cursor-agent acp` subprocess
// against a temporary PERSONA_HOME (never ~/.persona) and a compiled `personad` binary to prove
// end-to-end that node-spawned cursor-agent -> personad mcp passes `mcpAssistantOf` and invokes
// direct `task_list`.
//
// Run with:
//
//	env -u PERSONA_ASSISTANT -u JARVIS_ASSISTANT PERSONA_REAL_CURSOR_ACP=1 go test -v -count=1 -run TestCursorACPAssistantPoCRealLiveTaskList ./internal/node
func TestCursorACPAssistantPoCRealLiveTaskList(t *testing.T) {
	if os.Getenv("PERSONA_REAL_CURSOR_ACP") != "1" {
		t.Skip("set PERSONA_REAL_CURSOR_ACP=1 to run live reproduction against real cursor-agent acp")
	}
	if _, err := exec.LookPath("cursor-agent"); err != nil {
		t.Skipf("cursor-agent not installed: %v", err)
	}

	t.Setenv(cursorAssistantPoCEnv, "1")
	t.Setenv(cursorAssistantPoCSessionEnv, "")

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
		// Give cursor-agent its real ~/.config/cursor auth while Node and personad mcp
		// stay strictly pinned to the temporary PERSONA_HOME (n.dir).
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

	const wantAssistantSID = "700bc3fd-1c79-42e5-ac90-58d32b90a2a2"
	n, tempHome, snapshotCalls := setupCursorAssistantPoCSocketNode(t, wantAssistantSID)

	// Compile a real `personad` binary into the temporary directory so real `cursor-agent acp`
	// spawns real `personad mcp` against the isolated temporary PERSONA_HOME (`n.dir`).
	personadBin := filepath.Join(tempHome, "personad")
	buildCmd := exec.Command("go", "build", "-o", personadBin, "./cmd/personad")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build personad: %v\n%s", err, string(out))
	}
	n.bin = personadBin

	workDir := filepath.Join(tempHome, "workspace")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Logf("isolated temp PERSONA_HOME=%s workDir=%s", n.dir, workDir)

	prompt := "Call the direct Persona MCP tool named `task_list` once with empty arguments `{}` (do NOT use `persona_tool_call` or shell commands). " +
		"Reply with one line: `TASK_COUNT=<open> FIRST=<title>`."

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	started, err := n.startCursorACPAssistantPoC(ctx, wantAssistantSID, runtimeStartParams{
		Cwd:            workDir,
		Prompt:         prompt,
		PermissionMode: proto.ModeBypass,
	})
	if err != nil {
		t.Fatalf("real cursor-agent startCursorACPAssistantPoC failed: %v", err)
	}
	cursorSID := started.SessionID
	if uuid, ok := cursor.ECursorACPUUIDFromID(cursorSID); ok {
		t.Cleanup(func() {
			_, _ = nodeCall(t, n, "session.close", map[string]any{"session_id": cursorSID})
			_ = os.RemoveAll(filepath.Join(cursor.ECursorACPSessionsRoot(realHome), uuid))
		})
	}

	var matchedTools, matchedCall *pocHubRecordedCall
	pollCursorACPCondition(t, 90*time.Second, 500*time.Millisecond, func() bool {
		for _, c := range snapshotCalls() {
			cCopy := c
			if c.Method == "mcp.tools" && c.Assistant && c.SessionID == wantAssistantSID {
				matchedTools = &cCopy
			}
			if c.Method == "mcp.call" && c.Name == "task_list" && c.Assistant && c.SessionID == wantAssistantSID {
				matchedCall = &cCopy
			}
		}
		return matchedTools != nil && matchedCall != nil
	})

	// Also wait briefly for the assistant reply item to settle so we can log the model's exact answer.
	var replySummary string
	pollCursorACPCondition(t, 30*time.Second, 500*time.Millisecond, func() bool {
		rawItems, err := nodeCall(t, n, "session.items", map[string]any{"session_id": cursorSID, "limit": 20})
		if err != nil {
			return false
		}
		var page struct {
			Items []proto.Item `json:"items"`
		}
		if json.Unmarshal(rawItems, &page) != nil {
			return false
		}
		for _, it := range page.Items {
			if it.Role == "assistant" && it.Kind == "text" && strings.Contains(it.Text, "TASK_COUNT=") {
				replySummary = strings.TrimSpace(it.Text)
				return true
			}
		}
		return false
	})

	t.Logf("LIVE_POC_EVIDENCE temp_persona_home=%s cursor_sid=%s bound_assistant_sid=%s mcp_tools=%+v mcp_call=%+v reply=%q",
		n.dir, cursorSID, wantAssistantSID, *matchedTools, *matchedCall, replySummary)
	if fmt.Sprint(matchedCall.Name) != "task_list" || !matchedCall.Assistant || matchedCall.SessionID != wantAssistantSID {
		t.Fatalf("unexpected matchedCall: %+v", matchedCall)
	}
}
