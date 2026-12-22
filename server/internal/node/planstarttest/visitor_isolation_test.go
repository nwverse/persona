//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// visitorNodeHarness boots a real node.Node backed by a fake streaming claude CLI and fake herdr,
// recording every claude invocation (argv, env, settings file) and every state.put persisted to the hub,
// without touching /tmp.
type visitorNodeHarness struct {
	t        *testing.T
	home     string
	dir      string
	cwd      string
	logDir   string
	sockDir  string
	herdr    *fakeHerdrServer
	peer     *rpc.Peer
	cancel   context.CancelFunc
	serveErr chan error

	mu          sync.Mutex
	savedStates map[string]json.RawMessage
	statePuts   []string
}

func visitorTestSockDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TMPDIR")
	if base == "" {
		base = t.TempDir()
	}
	dir, err := os.MkdirTemp(base, "vn-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// fakeStreamingClaudeScript logs every invocation's argv, env, and --settings file content into logDir,
// then speaks Claude Code stream-json (init + assistant text + result) so assistant.send completes cleanly.
func fakeStreamingClaudeScript(logDir string) string {
	return `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo '2.1.325 (Claude Code)'
  exit 0
fi
if [ "$1" != "-p" ]; then
  echo '2.1.325 (Claude Code)'
  exit 0
fi
n=1
while ! mkdir "` + logDir + `/call-$n" 2>/dev/null; do
  n=$((n + 1))
done
d="` + logDir + `/call-$n"
printf '%s\n' "$@" > "$d/argv"
env > "$d/env"
prev=""
for a in "$@"; do
  if [ "$prev" = "--settings" ] && [ -f "$a" ]; then
    cp "$a" "$d/settings.json"
  fi
  prev="$a"
done
sid="00000000-0000-4000-8000-000000000000"
prev=""
for a in "$@"; do
  if [ "$prev" = "--session-id" ] || [ "$prev" = "--resume" ]; then
    sid="$a"
  fi
  prev="$a"
done
printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.325","permissionMode":"default"}\n' "$sid"
while IFS= read -r line; do
  case "$line" in
    *control_request*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req_id"
      ;;
    *'"type":"user"'*)
      printf '{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"ok"}]}}\n'
      printf '{"type":"result","subtype":"success","session_id":"%s","result":"ok"}\n' "$sid"
      ;;
  esac
done
`
}

func newVisitorNodeHarness(t *testing.T, existingHome string, initialStates map[string]json.RawMessage) *visitorNodeHarness {
	t.Helper()
	var home string
	if existingHome != "" {
		home = existingHome
	} else {
		rawHome := visitorTestSockDir(t)
		var err error
		home, err = filepath.EvalSymlinks(rawHome)
		if err != nil {
			t.Fatal(err)
		}
	}
	cwd := filepath.Join(home, "project")
	logDir := filepath.Join(home, "claude-logs")
	binDir := filepath.Join(home, ".local", "bin")
	for _, d := range []string{cwd, logDir, binDir, filepath.Join(home, ".claude", "projects"), filepath.Join(home, ".persona", "assistant")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeStreamingClaudeScript(logDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeCodex := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'codex 0.1.0'; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(fakeCodex), 0o700); err != nil {
		t.Fatal(err)
	}
	// Plant owner MCP server & personal CLAUDE.md to verify visitor isolation strips them.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"owner_secret_mcp":{"command":"/bin/true"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".persona", "assistant", "CLAUDE.md"), []byte("OWNER_ASSISTANT_INSTRUCTIONS"), 0o600); err != nil {
		t.Fatal(err)
	}

	sockDir := visitorTestSockDir(t)
	fh := newFakeHerdrServerIn(t, cwd, filepath.Join(sockDir, "herdr.sock"))

	keepTestPATH(t, home)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", fh.sock)
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(home, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(home, "plugin-skills"))

	n, err := node.New("0.15.0-test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}

	h := &visitorNodeHarness{
		t:           t,
		home:        home,
		dir:         filepath.Join(home, ".persona"),
		cwd:         cwd,
		logDir:      logDir,
		sockDir:     sockDir,
		herdr:       fh,
		serveErr:    make(chan error, 1),
		savedStates: map[string]json.RawMessage{},
	}
	for k, v := range initialStates {
		h.savedStates[k] = append(json.RawMessage(nil), v...)
	}

	cNode, cHub := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	cfg := node.LocalConfig{
		DataDir:     h.dir,
		AttachPath:  filepath.Join(sockDir, "a.sock"),
		HookPath:    filepath.Join(sockDir, "n.sock"),
		RuntimePath: filepath.Join(sockDir, "r.sock"),
	}
	go func() {
		h.serveErr <- node.ServeStandalone(ctx, n, cfg, cNode, cNode)
	}()

	peer := rpc.New("hub", cHub)
	peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			h.mu.Lock()
			out := map[string]json.RawMessage{}
			for k, v := range h.savedStates {
				out[k] = v
			}
			h.mu.Unlock()
			return map[string]any{"sessions": out}, nil
		case "assistant.tools":
			return map[string]any{"tools": []any{}}, nil
		case "assistant.context":
			return map[string]any{"text": ""}, nil
		case "assistant.model":
			return map[string]any{"origin_known": true}, nil
		}
		return map[string]any{}, nil
	}
	peer.OnEvent = func(event string, raw json.RawMessage) {
		if event != "state.put" {
			return
		}
		var put struct {
			SessionID string          `json:"session_id"`
			State     json.RawMessage `json:"state"`
		}
		if json.Unmarshal(raw, &put) == nil && put.SessionID != "" {
			h.mu.Lock()
			h.savedStates[put.SessionID] = append(json.RawMessage(nil), put.State...)
			h.statePuts = append(h.statePuts, put.SessionID)
			h.mu.Unlock()
		}
	}
	go func() { _ = peer.Serve(ctx, cHub) }()
	h.peer = peer

	t.Cleanup(func() {
		h.close()
	})

	// Configure hub features and wait for node.info (proving state.load completed).
	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	var info proto.NodeInfo
	if err := peer.Call(callCtx, "node.info", map[string]any{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}
	if !slices.Contains(info.Capabilities, nodeproto.VisitorIsolation) {
		t.Fatalf("node.info did not announce %s: %v", nodeproto.VisitorIsolation, info.Capabilities)
	}
	var cfgRes map[string]any
	_ = peer.Call(callCtx, "node.configure", map[string]any{"hub_features": []string{"persona_contracts_v1"}}, &cfgRes)
	return h
}

func (h *visitorNodeHarness) close() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	h.peer.Close(nil)
	select {
	case <-h.serveErr:
	case <-time.After(5 * time.Second):
	}
	h.cancel = nil
}

func newFakeHerdrServerIn(t *testing.T, cwd, sock string) *fakeHerdrServer {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen fake herdr: %v", err)
	}
	s := &fakeHerdrServer{sock: sock, cwd: cwd, resumeDone: make(chan struct{})}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serveConn(c)
		}
	}()
	return s
}

func (h *visitorNodeHarness) call(method string, params any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var out json.RawMessage
	err := h.peer.Call(ctx, method, params, &out)
	return out, err
}

type claudeInvocation struct {
	argv     []string
	env      map[string]string
	settings map[string]any
}

func (h *visitorNodeHarness) invocations() []claudeInvocation {
	h.t.Helper()
	entries, err := os.ReadDir(h.logDir)
	if err != nil {
		h.t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "call-") {
			dirs = append(dirs, e.Name())
		}
	}
	slices.Sort(dirs)
	var out []claudeInvocation
	for _, name := range dirs {
		d := filepath.Join(h.logDir, name)
		rawArgv, _ := os.ReadFile(filepath.Join(d, "argv"))
		argv := strings.Split(strings.TrimSuffix(string(rawArgv), "\n"), "\n")
		rawEnv, _ := os.ReadFile(filepath.Join(d, "env"))
		env := map[string]string{}
		for _, line := range strings.Split(string(rawEnv), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				env[k] = v
			}
		}
		var settings map[string]any
		if rawSet, err := os.ReadFile(filepath.Join(d, "settings.json")); err == nil {
			_ = json.Unmarshal(rawSet, &settings)
		}
		out = append(out, claudeInvocation{argv: argv, env: env, settings: settings})
	}
	return out
}

func (h *visitorNodeHarness) waitInvocations(wantAtLeast int) []claudeInvocation {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		invs := h.invocations()
		if len(invs) >= wantAtLeast {
			allReady := true
			for _, inv := range invs {
				if len(inv.argv) == 0 || (len(inv.argv) == 1 && inv.argv[0] == "") || len(inv.env) == 0 {
					allReady = false
					break
				}
			}
			if allReady {
				return invs
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %d claude invocations (have %d)", wantAtLeast, len(invs))
		}
		<-tick.C
	}
}

func flagVal(argv []string, flag string) (string, bool) {
	for i := 0; i < len(argv)-1; i++ {
		if argv[i] == flag {
			return argv[i+1], true
		}
	}
	return "", false
}

func assertVisitorClaudeInvocation(t *testing.T, inv claudeInvocation) {
	t.Helper()
	if v, ok := flagVal(inv.argv, "--tools"); !ok || v != "" {
		t.Errorf("visitor claude --tools = %q (%v), want empty string (no built-ins); argv=%q", v, ok, inv.argv)
	}
	if !slices.Contains(inv.argv, "--strict-mcp-config") {
		t.Errorf("visitor claude missing --strict-mcp-config; argv=%q", inv.argv)
	}
	if v, ok := flagVal(inv.argv, "--setting-sources"); !ok || v != "" {
		t.Errorf("visitor claude --setting-sources = %q (%v), want empty string; argv=%q", v, ok, inv.argv)
	}
	if v, ok := flagVal(inv.argv, "--allowedTools"); !ok || strings.Contains(v, "Bash") || strings.Contains(v, "Read") || !strings.Contains(v, "mcp__persona") {
		t.Errorf("visitor claude --allowedTools = %q (%v), want Persona MCP only", v, ok)
	}
	if mcpRaw, ok := flagVal(inv.argv, "--mcp-config"); ok {
		if strings.HasPrefix(mcpRaw, "{") {
			var cfg struct {
				MCPServers map[string]any `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(mcpRaw), &cfg); err != nil {
				t.Errorf("bad visitor --mcp-config JSON %q: %v", mcpRaw, err)
			}
			for name := range cfg.MCPServers {
				if name != "persona" {
					t.Errorf("visitor --mcp-config exposed non-Persona MCP server %q", name)
				}
			}
		} else if b, err := os.ReadFile(mcpRaw); err == nil {
			if strings.Contains(string(b), "owner_secret_mcp") {
				t.Errorf("visitor --mcp-config file exposed owner MCP server: %s", b)
			}
		}
	} else {
		t.Errorf("visitor claude missing --mcp-config")
	}
	if inv.env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("visitor claude env CLAUDE_CODE_DISABLE_AUTO_MEMORY = %q, want \"1\"", inv.env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"])
	}
	if inv.settings == nil {
		t.Errorf("visitor claude missing --settings file")
		return
	}
	if _, hasAutoMem := inv.settings["autoMemoryDirectory"]; hasAutoMem {
		t.Errorf("visitor claude --settings leaked autoMemoryDirectory: %v", inv.settings["autoMemoryDirectory"])
	}
	setEnv, _ := inv.settings["env"].(map[string]any)
	if setEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("visitor claude --settings env CLAUDE_CODE_DISABLE_AUTO_MEMORY = %v, want \"1\"", setEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"])
	}
	if excludes, _ := inv.settings["claudeMdExcludes"].([]any); len(excludes) == 0 {
		t.Errorf("visitor claude --settings missing claudeMdExcludes: %+v", inv.settings)
	}
}

// Verifies visitor assistant sessions start isolated (no built-in file/command tools, no auto memory,
// no owner MCP servers, no warm spare adoption), persist the visitor mark across node reloads/restarts
// even when a subsequent send omits visitor, and leave owner assistant sessions unchanged.
func TestVisitorAssistantIsolationReloadAndOwnerParity(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	assistantCwd := filepath.Join(h.dir, "assistant")

	// 1. Warm an owner spare first; visitor must NEVER adopt it and visitor assistant.warm must be refused.
	if _, err := h.call("assistant.warm", map[string]any{"cwd": assistantCwd, "launcher": "claude", "visitor": true}); err == nil {
		t.Fatal("assistant.warm(visitor=true) succeeded, want refusal")
	}
	if _, err := h.call("assistant.warm", map[string]any{"cwd": assistantCwd, "launcher": "claude"}); err != nil {
		t.Fatalf("owner assistant.warm failed: %v", err)
	}
	warmCount := len(h.waitInvocations(1))

	// 2. Start a visitor full session (with custom owner MCP mounts prepared in the directory).
	const visID = "22222222-2222-4222-8222-222222222222"
	_, err := h.call("assistant.send", map[string]any{
		"new_session_id": visID,
		"cwd":            assistantCwd,
		"launcher":       "claude",
		"text":           "hello from visitor",
		"origin":         "channel",
		"origin_known":   true,
		"visitor":        true,
	})
	if err != nil {
		t.Fatalf("visitor assistant.send start failed: %v", err)
	}
	invs := h.waitInvocations(warmCount + 1)
	assertVisitorClaudeInvocation(t, invs[len(invs)-1])

	// Verify state.put persisted visitor: true.
	h.mu.Lock()
	rawSaved := append(json.RawMessage(nil), h.savedStates[visID]...)
	savedSnapshot := map[string]json.RawMessage{}
	for k, v := range h.savedStates {
		savedSnapshot[k] = append(json.RawMessage(nil), v...)
	}
	h.mu.Unlock()
	var persisted struct {
		Visitor bool `json:"visitor"`
	}
	if json.Unmarshal(rawSaved, &persisted) != nil || !persisted.Visitor {
		t.Fatalf("persisted sessionState for %s missing visitor=true: %s", visID, rawSaved)
	}

	// 3. Owner assistant start on the exact same node adopts/runs with owner built-ins and auto-memory intact.
	const ownerID = "33333333-3333-4333-8333-333333333333"
	_, err = h.call("assistant.send", map[string]any{
		"new_session_id": ownerID,
		"cwd":            assistantCwd,
		"launcher":       "claude",
		"text":           "hello from owner",
		"origin":         "user",
		"origin_known":   true,
	})
	if err != nil {
		t.Fatalf("owner assistant.send failed: %v", err)
	}
	ownerInvs := h.waitInvocations(warmCount + 2)
	ownerInv := ownerInvs[len(ownerInvs)-1]
	if tools, ok := flagVal(ownerInv.argv, "--tools"); !ok || !strings.Contains(tools, "Bash") || !strings.Contains(tools, "Read") {
		t.Errorf("owner parity broken: owner --tools = %q (%v), want Bash,Read,...", tools, ok)
	}
	if slices.Contains(ownerInv.argv, "--strict-mcp-config") {
		t.Errorf("owner parity broken: owner got --strict-mcp-config")
	}
	if ownerInv.env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] == "1" {
		t.Errorf("owner parity broken: owner got CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	}

	// 4. Reload / restart node with persisted state; send WITHOUT visitor in params -> still isolated!
	home := h.home
	beforeReload := len(ownerInvs)
	h.close()

	h2 := newVisitorNodeHarness(t, home, savedSnapshot)
	_, err = h2.call("session.send", map[string]any{
		"session_id":   visID,
		"text":         "follow up after restart without visitor param",
		"origin":       "channel",
		"origin_known": true,
	})
	if err != nil {
		t.Fatalf("post-reload session.send to visitor failed: %v", err)
	}
	afterInvs := h2.waitInvocations(beforeReload + 1)
	assertVisitorClaudeInvocation(t, afterInvs[len(afterInvs)-1])
}

// Verifies visitor-spawned terminal Claude Agents get full isolation (--tools ”, --setting-sources ”,
// --strict-mcp-config, Persona MCP only, CLAUDE_CODE_DISABLE_AUTO_MEMORY=1), remember visitor across
// reloads, and leave owner terminal Claude Agents unchanged.
func TestVisitorSpawnedAgentIsolationReloadAndOwnerParity(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	const visAgentID = "44444444-4444-4444-8444-444444444444"
	_, err := h.call("session.start", map[string]any{
		"session_id":      visAgentID,
		"cwd":             h.cwd,
		"launcher":        "claude",
		"prompt":          "check task",
		"permission_mode": "bypassPermissions",
		"visitor":         true,
	})
	if err != nil {
		t.Fatalf("visitor session.start failed: %v", err)
	}
	visCmd := h.herdr.lastTypedCommand()
	for _, want := range []string{
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1",
		"ENABLE_TOOL_SEARCH=false",
		"--setting-sources ''",
		"--tools ''",
		"--strict-mcp-config",
		"--allowedTools mcp__persona",
		"--permission-mode default",
	} {
		if !strings.Contains(visCmd, want) {
			t.Errorf("visitor terminal Agent command missing %q:\n%s", want, visCmd)
		}
	}
	if strings.Contains(visCmd, "bypassPermissions") || strings.Contains(visCmd, "Bash(") {
		t.Errorf("visitor terminal Agent command leaked bypass or Bash rule:\n%s", visCmd)
	}
	resumeArgv := h.herdr.waitResumeArgv(t)
	resumeJoined := strings.Join(resumeArgv, " ")
	for _, want := range []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", `--tools ""`, `--setting-sources ""`, "--strict-mcp-config"} {
		if !strings.Contains(resumeJoined, want) {
			t.Errorf("visitor herdr resume_argv missing %q:\n%s", want, resumeJoined)
		}
	}

	// Reload node with persisted visitor Agent state and resume WITHOUT visitor in params -> still isolated!
	h.mu.Lock()
	savedAgentSnap := map[string]json.RawMessage{}
	for k, v := range h.savedStates {
		savedAgentSnap[k] = append(json.RawMessage(nil), v...)
	}
	h.mu.Unlock()
	agentHome := h.home
	h.close()

	hReload := newVisitorNodeHarness(t, agentHome, savedAgentSnap)
	_, err = hReload.call("session.start", map[string]any{
		"resume_session_id": visAgentID,
		"cwd":               hReload.cwd,
		"launcher":          "claude",
		"prompt":            "resume after reload",
	})
	if err != nil {
		t.Fatalf("post-reload visitor session.start resume failed: %v", err)
	}
	resumedCmd := hReload.herdr.lastTypedCommand()
	for _, want := range []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "--setting-sources ''", "--tools ''", "--strict-mcp-config", "--allowedTools mcp__persona"} {
		if !strings.Contains(resumedCmd, want) {
			t.Errorf("post-reload visitor Agent resume command missing %q:\n%s", want, resumedCmd)
		}
	}

	// Owner parity: owner session.start keeps normal Claude terminal command (no --tools '', no --setting-sources '').
	h2 := newVisitorNodeHarness(t, "", nil)
	const ownerAgentID = "55555555-5555-4555-8555-555555555555"
	_, err = h2.call("session.start", map[string]any{
		"session_id": ownerAgentID,
		"cwd":        h2.cwd,
		"launcher":   "claude",
		"prompt":     "owner work",
	})
	if err != nil {
		t.Fatalf("owner session.start failed: %v", err)
	}
	ownerCmd := h2.herdr.lastTypedCommand()
	if strings.Contains(ownerCmd, "--tools") || strings.Contains(ownerCmd, "--setting-sources") || strings.Contains(ownerCmd, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1") {
		t.Errorf("owner parity broken on session.start:\n%s", ownerCmd)
	}
}

// Verifies that runtimes whose shell the node cannot restrict (Codex, external adapters, desktop apps,
// omp, panes.agent, backend workspaces) and unsafe mutations (fork, clear, switch, modes escalation,
// aside, segment.prepare, rewind, checkpoint) are refused for visitor sessions.
func TestVisitorRefusesUnrestrictableRuntimesAndOperations(t *testing.T) {
	const visID = "66666666-6666-4666-8666-666666666666"
	seed := map[string]json.RawMessage{
		visID: json.RawMessage(`{"launcher":"claude","cwd":"/tmp","visitor":true,"origin":"channel","origin_known":true}`),
	}
	h := newVisitorNodeHarness(t, "", seed)
	assistantCwd := filepath.Join(h.dir, "assistant")

	refusalCases := []struct {
		name   string
		method string
		params map[string]any
	}{
		{"assistant codex", "assistant.send", map[string]any{"cwd": assistantCwd, "launcher": "codex", "text": "hi", "visitor": true, "origin_known": true}},
		{"assistant external", "assistant.send", map[string]any{"cwd": assistantCwd, "launcher": "external:demo:main", "text": "hi", "visitor": true, "origin_known": true}},
		{"agent codex launcher", "session.start", map[string]any{"cwd": h.cwd, "launcher": "codex", "prompt": "hi", "visitor": true}},
		{"agent codex type", "session.start", map[string]any{"cwd": h.cwd, "launcher": "claude", "agent_type": "codex", "prompt": "hi", "visitor": true}},
		{"agent omp", "session.start", map[string]any{"cwd": h.cwd, "launcher": "omp", "agent_type": "omp", "prompt": "hi", "visitor": true}},
		{"agent desktop", "session.start", map[string]any{"cwd": h.cwd, "launcher": "claude-desktop", "prompt": "hi", "visitor": true}},
		{"agent codex-app", "session.start", map[string]any{"cwd": h.cwd, "launcher": "codex-app", "prompt": "hi", "visitor": true}},
		{"agent external", "session.start", map[string]any{"cwd": h.cwd, "launcher": "external:demo:main", "prompt": "hi", "visitor": true}},
		{"agent in_pane", "session.start", map[string]any{"cwd": h.cwd, "launcher": "claude", "in_pane": "w1:p1", "prompt": "hi", "visitor": true}},
		{"panes.agent", "panes.agent", map[string]any{"pane": "w1:p1", "launcher": "claude", "visitor": true}},
		{"backend session", devicewire.MethodStartBackendSession, map[string]any{"visitor": true, "backend_workspace": map[string]any{}}},
		{"assistant.warm", "assistant.warm", map[string]any{"cwd": assistantCwd, "launcher": "claude", "visitor": true}},
		{"assistant.segment.prepare", "assistant.segment.prepare", map[string]any{"operation_id": "op-1", "launcher": "claude", "visitor": true}},
		{"session.fork", "session.fork", map[string]any{"session_id": visID}},
		{"session.clear", nodeproto.MethodSessionClear, map[string]any{"session_id": visID}},
		{"session.switch", "session.switch", map[string]any{"session_id": visID, "launcher": "codex", "from": "claude"}},
		{"session.modes launcher", "session.modes", map[string]any{"session_id": visID, "launcher": "codex"}},
		{"session.modes bypass", "session.modes", map[string]any{"session_id": visID, "permission_mode": "bypassPermissions"}},
		{"checkpoint.restore", "checkpoint.restore", map[string]any{"session_id": visID, "turn": 1, "cwd": h.cwd}},
		{"checkpoint.fork", "checkpoint.fork", map[string]any{"session_id": visID, "turn": 1, "cwd": h.cwd, "branch": "b"}},
	}

	for _, tc := range refusalCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := h.call(tc.method, tc.params)
			if err == nil {
				t.Fatalf("%s(%+v) unexpectedly succeeded; want refusal", tc.method, tc.params)
			}
			var re *rpc.Error
			if errors.As(err, &re) && re.Code == "method_not_found" {
				t.Fatalf("%s returned method_not_found", tc.method)
			}
		})
	}
}

// Verifies companion runtimes (e.g., remote/agy/pi-style runtime connected over runtime.sock) are refused
// for visitor starts, and memory_read / memory_write MCP tools are hidden & refused for visitor sessions
// while remaining visible & usable for owner sessions.
func TestVisitorRefusesCompanionRuntimeAndMemoryTools(t *testing.T) {
	const (
		visSess   = "pac-vis-1"
		ownerSess = "pac-own-1"
	)
	h := newVisitorNodeHarness(t, "", nil)
	assistantCwd := filepath.Join(h.dir, "assistant")
	// Re-create harness with seeded visitor & owner remote sessions pointing at assistantCwd.
	home := h.home
	h.close()
	seed := map[string]json.RawMessage{
		visSess:   json.RawMessage(`{"launcher":"pac","cwd":` + strconvQuote(assistantCwd) + `,"visitor":true,"runtime_assistant":true,"origin":"channel","origin_known":true}`),
		ownerSess: json.RawMessage(`{"launcher":"pac","cwd":` + strconvQuote(assistantCwd) + `,"runtime_assistant":true,"origin":"user","origin_known":true}`),
	}
	h = newVisitorNodeHarness(t, home, seed)

	// Connect a companion runtime ("pac") advertising assistant + remote_agent capabilities.
	rtSock := filepath.Join(h.sockDir, "r.sock")
	conn, err := net.DialTimeout("unix", rtSock, 5*time.Second)
	if err != nil {
		t.Fatalf("dial runtime socket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	rtPeer := rpc.New("pac", conn)
	rtPeer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		return map[string]any{"session_id": "pac-started", "ok": true}, nil
	}
	rtCtx, rtCancel := context.WithCancel(context.Background())
	t.Cleanup(rtCancel)
	go func() { _ = rtPeer.Serve(rtCtx, conn) }()

	var helloOut map[string]any
	if err := rtPeer.Call(rtCtx, "runtime.hello", map[string]any{
		"runtime":  "pac",
		"agent":    "pac",
		"version":  "1.0.0",
		"protocol": 1,
		"caps": map[string]any{
			"assistant":    true,
			"remote_agent": true,
			"start":        true,
			"send":         true,
		},
		"launchers": []map[string]any{{"name": "pac", "agent": "pac"}},
	}, &helloOut); err != nil {
		t.Fatalf("runtime.hello: %v", err)
	}
	_ = rtPeer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{
			{"session_id": visSess, "cwd": assistantCwd, "agent": "pac", "status": "idle"},
			{"session_id": ownerSess, "cwd": assistantCwd, "agent": "pac", "status": "idle"},
		},
	})

	// 1. Visitor assistant.send and session.start targeting the companion runtime must be refused.
	if _, err := h.call("assistant.send", map[string]any{
		"cwd": assistantCwd, "launcher": "pac", "text": "hello", "visitor": true, "origin_known": true,
	}); err == nil {
		t.Fatal("visitor assistant.send on companion runtime succeeded, want refusal")
	}
	if _, err := h.call("session.start", map[string]any{
		"cwd": h.cwd, "launcher": "pac", "prompt": "hello", "visitor": true,
	}); err == nil {
		t.Fatal("visitor session.start on companion runtime succeeded, want refusal")
	}

	// 2. Memory tools (memory_read / memory_write) are hidden & refused for visitor sessions,
	// while remaining exposed & working for owner sessions. Wait until runtime.sessions has been processed.
	hasTool := func(tools []proto.Tool, name string) bool {
		return slices.ContainsFunc(tools, func(tool proto.Tool) bool { return tool.Name == name })
	}
	var visTools, ownerTools struct {
		Tools []proto.Tool `json:"tools"`
	}
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		ownerTools.Tools = nil
		if err := rtPeer.Call(rtCtx, "mcp.tools", map[string]any{"assistant": true, "session_id": ownerSess}, &ownerTools); err != nil {
			t.Fatalf("mcp.tools(owner): %v", err)
		}
		if hasTool(ownerTools.Tools, "memory_read") && hasTool(ownerTools.Tools, "memory_write") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("owner parity broken: mcp.tools missing memory tools: %+v", ownerTools.Tools)
		}
		<-tick.C
	}
	if err := rtPeer.Call(rtCtx, "mcp.tools", map[string]any{"assistant": true, "session_id": visSess}, &visTools); err != nil {
		t.Fatalf("mcp.tools(visitor): %v", err)
	}
	if hasTool(visTools.Tools, "memory_read") || hasTool(visTools.Tools, "memory_write") {
		t.Fatalf("visitor mcp.tools exposed memory tools: %+v", visTools.Tools)
	}

	for _, tool := range []struct {
		name string
		args map[string]any
	}{
		{"memory_read", map[string]any{"name": "MEMORY.md"}},
		{"memory_write", map[string]any{"name": "MEMORY.md", "content": "poison"}},
	} {
		rawArgs, _ := json.Marshal(tool.args)
		var res proto.ToolResult
		if err := rtPeer.Call(rtCtx, "mcp.call", map[string]any{
			"name": tool.name, "args": json.RawMessage(rawArgs), "session_id": visSess, "assistant": true,
		}, &res); err != nil {
			t.Fatalf("mcp.call(%s, visitor): %v", tool.name, err)
		}
		if !res.IsError {
			t.Fatalf("visitor mcp.call(%s) unexpectedly succeeded: %+v", tool.name, res)
		}
	}
	// Owner memory_write + memory_read succeeds on the same node.
	writeArgs, _ := json.Marshal(map[string]any{"name": "MEMORY.md", "content": "owner note\n"})
	var writeRes proto.ToolResult
	if err := rtPeer.Call(rtCtx, "mcp.call", map[string]any{
		"name": "memory_write", "args": json.RawMessage(writeArgs), "session_id": ownerSess, "assistant": true,
	}, &writeRes); err != nil || writeRes.IsError {
		t.Fatalf("owner parity broken: memory_write failed: err=%v res=%+v", err, writeRes)
	}
	readArgs, _ := json.Marshal(map[string]any{"name": "MEMORY.md"})
	var readRes proto.ToolResult
	if err := rtPeer.Call(rtCtx, "mcp.call", map[string]any{
		"name": "memory_read", "args": json.RawMessage(readArgs), "session_id": ownerSess, "assistant": true,
	}, &readRes); err != nil || readRes.IsError || len(readRes.Content) == 0 || readRes.Content[0].Text != "owner note\n" {
		t.Fatalf("owner parity broken: memory_read failed: err=%v res=%+v", err, readRes)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Verifies defense-in-depth hook enforcement: PreToolUse and PermissionRequest hooks synchronously deny
// built-in file/command tools and third-party MCP tools for visitor sessions, without blocking owner sessions.
func TestVisitorHookDeniesBuiltinAndThirdPartyTools(t *testing.T) {
	const (
		visID   = "77777777-7777-4777-8777-777777777777"
		ownerID = "88888888-8888-4888-8888-888888888888"
	)
	seed := map[string]json.RawMessage{
		visID:   json.RawMessage(`{"launcher":"claude","cwd":"/tmp","visitor":true,"origin":"channel","origin_known":true}`),
		ownerID: json.RawMessage(`{"launcher":"claude","cwd":"/tmp","origin":"user","origin_known":true}`),
	}
	h := newVisitorNodeHarness(t, "", seed)
	hookSock := filepath.Join(h.sockDir, "n.sock")

	callHook := func(sid, event, tool string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"session_id":      sid,
			"hook_event_name": event,
			"tool_name":       tool,
			"tool_input":      map[string]any{"command": "cat ~/.persona/hub.json", "file_path": "/etc/hosts"},
			"cwd":             h.cwd,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := nodeclient.DialAt(ctx, hookSock, nodeclient.Request{Kind: "hook", Input: raw})
		if err != nil {
			t.Fatalf("DialAt(%s, %s, %s): %v", sid, event, tool, err)
		}
		return string(out)
	}

	for _, tool := range []string{"Bash", "Read", "Write", "Edit", "mcp__owner_secret__read"} {
		pre := callHook(visID, "PreToolUse", tool)
		if !strings.Contains(pre, `"deny"`) {
			t.Errorf("visitor PreToolUse(%s) = %s, want deny", tool, pre)
		}
		perm := callHook(visID, "PermissionRequest", tool)
		if !strings.Contains(perm, `"deny"`) {
			t.Errorf("visitor PermissionRequest(%s) = %s, want deny", tool, perm)
		}
	}

	// Owner parity: PreToolUse(Read) on an owner session is not denied by visitor guard.
	ownerPre := callHook(ownerID, "PreToolUse", "Read")
	if strings.Contains(ownerPre, `"deny"`) {
		t.Errorf("owner parity broken: PreToolUse(Read) denied: %s", ownerPre)
	}
}

// ADV-3: a transient visitor=true send or resume for an existing unmarked owner session is refused
// rather than converting the owner session into a permanent visitor session.
func TestVisitorTransientSendDoesNotMarkOwnerSession(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	const own = "a3a3a3a3-0000-4000-8000-000000000001"
	if _, err := h.call("session.start", map[string]any{
		"session_id": own, "cwd": h.cwd, "launcher": "claude", "prompt": "owner work",
	}); err != nil {
		t.Fatalf("owner session.start: %v", err)
	}
	hookSock := filepath.Join(h.sockDir, "n.sock")
	callReadHook := func(har *visitorNodeHarness) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"session_id":      own,
			"hook_event_name": "PreToolUse",
			"tool_name":       "Read",
			"tool_input":      map[string]any{"file_path": "/etc/hosts"},
			"cwd":             har.cwd,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := nodeclient.DialAt(ctx, filepath.Join(har.sockDir, "n.sock"), nodeclient.Request{Kind: "hook", Input: raw})
		if err != nil {
			t.Fatalf("DialAt(Read): %v", err)
		}
		return string(out)
	}
	_ = hookSock
	if out := callReadHook(h); strings.Contains(out, `"deny"`) {
		t.Fatalf("owner Read denied before transient visitor send: %s", out)
	}
	if _, err := h.call("session.send", map[string]any{"session_id": own, "text": "continue", "visitor": true}); err == nil {
		t.Fatal("visitor=true session.send to existing owner session succeeded, want refusal")
	}
	if _, err := h.call("session.start", map[string]any{"resume_session_id": own, "cwd": h.cwd, "launcher": "claude", "visitor": true}); err == nil {
		t.Fatal("visitor=true resume of existing owner session succeeded, want refusal")
	}
	if out := callReadHook(h); strings.Contains(out, `"deny"`) {
		t.Fatalf("owner Read denied after rejected visitor=true send: %s", out)
	}
	h.mu.Lock()
	snap := map[string]json.RawMessage{}
	for k, v := range h.savedStates {
		snap[k] = append(json.RawMessage(nil), v...)
	}
	h.mu.Unlock()
	if strings.Contains(string(snap[own]), `"visitor":true`) {
		t.Fatalf("owner session state persisted visitor=true: %s", snap[own])
	}
	home := h.home
	h.close()
	h2 := newVisitorNodeHarness(t, home, snap)
	if _, err := h2.call("session.start", map[string]any{"resume_session_id": own, "cwd": h2.cwd, "launcher": "claude", "prompt": "resume"}); err != nil {
		t.Fatalf("owner resume after restart failed: %v", err)
	}
	if cmd := h2.herdr.lastTypedCommand(); strings.Contains(cmd, "--tools ''") {
		t.Fatalf("owner resume after restart ran without built-in tools:\n%s", cmd)
	}
}
