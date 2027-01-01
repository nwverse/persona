package sessionops_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func dialHookRaw(t *testing.T, n *testNode, req map[string]any) map[string]any {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(filepath.Dir(n.socket), "hook.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(patience))
	if err := json.NewEncoder(c).Encode(req); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(line, &out); err != nil {
		t.Fatalf("hook reply %s: %v", line, err)
	}
	return out
}

func hookToolNames(res map[string]any) []string {
	list, _ := res["tools"].([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			if name, ok := m["name"].(string); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

func hookCallText(res map[string]any) string {
	content, _ := res["content"].([]any)
	var out []string
	for _, x := range content {
		if m, ok := x.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				out = append(out, s)
			}
		}
	}
	return strings.Join(out, "\n")
}

func gateHookCommand(args []string) string {
	for _, arg := range args {
		if found := hookCommand.FindStringSubmatch(arg); found != nil && strings.Contains(arg, codexhooks.GateMatcher) {
			cmd, _ := strconv.Unquote(found[1])
			return cmd
		}
	}
	return ""
}

func gateHookKey(args []string) string {
	cmd := gateHookCommand(args)
	if fields := strings.Fields(cmd); len(fields) > 0 {
		return fields[len(fields)-1]
	}
	return ""
}

func TestNativeCodexBypassMCPGateToolsAndUploadConfirm(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("uses unix peer credentials and POSIX shell script")
	}
	if out, err := exec.Command("curl", "--help", "all").Output(); err != nil || !strings.Contains(string(out), "--fail-with-body") {
		t.Skip("curl here has no --fail-with-body")
	}

	var (
		apiMu   sync.Mutex
		apiReqs []struct{ Method, Path, Auth, Body string }
	)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		apiMu.Lock()
		apiReqs = append(apiReqs, struct{ Method, Path, Auth, Body string }{
			r.Method, r.URL.Path, r.Header.Get("Authorization"), string(body),
		})
		apiMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(api.Close)

	skillsDir := filepath.Join(t.TempDir(), "skills")
	t.Setenv("PERSONA_SKILLS_DIR", skillsDir)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	script := filepath.Join(skillsDir, "example", "scripts", "ex.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillsDir, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scriptBody := "#!/bin/bash\nset -euo pipefail\n" +
		"method=\"$1\"; path=\"$2\"; shift 2\n" +
		"upload=\"\"\n" +
		"while [ \"$#\" -gt 0 ]; do\n" +
		"  if [ \"$1\" = \"--upload\" ] && [ \"$#\" -ge 2 ]; then\n" +
		"    upload=\"$2\"; shift 2; continue\n" +
		"  fi\n" +
		"  shift\n" +
		"done\n" +
		"if [ -n \"$upload\" ]; then\n" +
		"  exec curl -sS --fail-with-body -X \"$method\" -H 'content-type: application/octet-stream' --data-binary \"@${upload}\" \"${EXAMPLE_BASE}/api/v1${path}\"\n" +
		"fi\n" +
		"exec curl -sS --fail-with-body -X \"$method\" \"${EXAMPLE_BASE}/api/v1${path}\"\n"
	fakeexe.WriteMode(t, script, scriptBody, 0o755)

	const gatedTool = "chat_api"
	gate := proto.CommandGate{
		Command:    "ex",
		Script:     "example/scripts/ex.sh",
		Title:      "Example",
		BaseEnv:    "EXAMPLE_BASE",
		PathPrefix: "/api/v1",
		Env:        map[string]string{"EXAMPLE_BASE": api.URL, "EXAMPLE_TOKEN": "test-token"},
		Auth:       &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"},
		Secret:     []string{"EXAMPLE_TOKEN"},
		Rules:      []proto.LarkRule{{Method: "GET", Path: "/me", Action: "allow"}},
		Tool:       &proto.GateTool{Name: gatedTool, Description: "Run ex."},
	}

	var (
		mu          sync.Mutex
		allowCard   = true
		denyMessage = ""
		hideTool    = false
		cards       []proto.Interaction
		hubMCPCalls int
	)

	origPath := os.Getenv("PATH")
	n := startNode(t, nil)
	toolPath := os.Getenv("PATH") + string(os.PathListSeparator) + origPath
	t.Setenv("PATH", toolPath)
	prevNodePath := workspace.NodePath.Current()
	workspace.NodePath.Reset(toolPath)
	t.Cleanup(func() { workspace.NodePath.Reset(prevNodePath) })
	n.setOnRequest(func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "assistant.lark":
			return proto.AssistantLark{Gates: []proto.CommandGate{gate}}, true, nil
		case "mcp.tools":
			reply := assistantwire.MCPToolsReply{
				Revision: "rev-1",
				Tools:    []proto.Tool{{Name: "ask_user", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			}
			if hideTool {
				reply.Revision = "rev-hidden"
				reply.ToolVisibility = &assistantwire.ToolVisibilityDecision{
					Mode:     assistantwire.ToolVisibilityCheck,
					Denylist: []string{gatedTool},
				}
			}
			return reply, true, nil
		case "mcp.call":
			hubMCPCalls++
			return proto.TextResult("hub-fallback", false), true, nil
		case "interaction.create":
			var asked struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			_ = json.Unmarshal(params, &asked)
			cards = append(cards, asked.Interaction)
			allow := allowCard
			return proto.Resolution{Allow: &allow, Message: denyMessage}, true, nil
		}
		return nil, false, nil
	})
	n.configure()

	nodeHome := filepath.Dir(filepath.Dir(n.socket))
	spaceCwd := filepath.Join(nodeHome, ".persona", "tracks", "direction-alpha")
	if err := os.MkdirAll(spaceCwd, 0o755); err != nil {
		t.Fatal(err)
	}

	selfCmd := &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}
	const provKey = "proc-native-codex"
	const sid = "01a19300-7e92-7073-9bb8-d2ad3126f328"
	p := nodeassistant.NewProcess(agentexec.ProcessStart{Agent: "codex", Cwd: spaceCwd, Cmd: selfCmd}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	c := nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: provKey}, nil)
	c.Opened(sid, codex.ThreadPermissions{}, nodekit.CodexPolicy{}, "", "", "", false)
	n.node.Assistants().Register("", provKey, p)
	t.Cleanup(func() { n.node.Assistants().Forget(sid, provKey, p) })

	// 1. Provisional startup mcp.tools exposes the gate MCP tool both before Named(sid)
	//    and in the Named(sid) -> ThreadOpened window while still indexed only by provKey.
	provTools := dialHookRaw(t, n, map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": provKey})
	if !strings.Contains(strings.Join(hookToolNames(provTools), ","), gatedTool) {
		t.Fatalf("provisional native codex mcp.tools hid %q: %v", gatedTool, hookToolNames(provTools))
	}
	p.Named(sid)
	windowTools := dialHookRaw(t, n, map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": provKey})
	if !strings.Contains(strings.Join(hookToolNames(windowTools), ","), gatedTool) {
		t.Fatalf("named-before-register native codex mcp.tools hid %q: %v", gatedTool, hookToolNames(windowTools))
	}
	mu.Lock()
	beforeWindowCall := hubMCPCalls
	mu.Unlock()
	dialHookRaw(t, n, map[string]any{
		"kind": "mcp.call", "name": gatedTool, "args": map[string]any{"args": []string{"GET", "/me"}},
		"assistant": true, "session_id": sid,
	})
	mu.Lock()
	afterWindowCall := hubMCPCalls
	mu.Unlock()
	if afterWindowCall != beforeWindowCall+1 {
		t.Fatalf("pre-registration mcp.call unexpectedly executed local gate tool (%d -> %d)", beforeWindowCall, afterWindowCall)
	}

	// 2. Named session in bypassPermissions inside a Space exposes and invokes the gate tool
	//    with phone confirmation for --upload writes.
	n.node.Assistants().Register(sid, provKey, p)
	namedTools := dialHookRaw(t, n, map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": sid})
	if !strings.Contains(strings.Join(hookToolNames(namedTools), ","), gatedTool) {
		t.Fatalf("named native codex mcp.tools hid %q: %v", gatedTool, hookToolNames(namedTools))
	}

	mediaPath := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(mediaPath, []byte("fake-video-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	beforeApprovedHub := hubMCPCalls
	mu.Unlock()
	res := dialHookRaw(t, n, map[string]any{
		"kind":       "mcp.call",
		"name":       gatedTool,
		"args":       map[string]any{"args": []string{"POST", "/conversations/feed-1/videos", "--upload", mediaPath}},
		"assistant":  true,
		"session_id": sid,
	})
	if res["is_error"] == true || !strings.Contains(hookCallText(res), `{"ok":true}`) {
		t.Fatalf("approved native codex gate --upload failed: %v", res)
	}
	mu.Lock()
	gotCards, gotHubCalls := len(cards), hubMCPCalls
	mu.Unlock()
	if gotCards != 1 || gotHubCalls != beforeApprovedHub {
		t.Fatalf("cards=%d hubCalls=%d->%d, want 1 card and 0 hub fallback calls", gotCards, beforeApprovedHub, gotHubCalls)
	}
	apiMu.Lock()
	gotReqs := append([]struct{ Method, Path, Auth, Body string }(nil), apiReqs...)
	apiMu.Unlock()
	if len(gotReqs) != 1 || gotReqs[0].Method != http.MethodPost || gotReqs[0].Path != "/api/v1/conversations/feed-1/videos" || gotReqs[0].Auth != "Bearer test-token" || gotReqs[0].Body != "fake-video-bytes" {
		t.Fatalf("upstream requests = %+v", gotReqs)
	}

	// 3. Phone denial returns the user's note and never hits upstream.
	mu.Lock()
	allowCard, denyMessage = false, "hold upload"
	mu.Unlock()
	denied := dialHookRaw(t, n, map[string]any{
		"kind":       "mcp.call",
		"name":       gatedTool,
		"args":       map[string]any{"args": []string{"POST", "/conversations/feed-1/videos", "--upload", mediaPath}},
		"assistant":  true,
		"session_id": sid,
	})
	if denied["is_error"] != true || !strings.Contains(hookCallText(denied), "hold upload") {
		t.Fatalf("denied native codex gate --upload = %v", denied)
	}
	apiMu.Lock()
	reqCount := len(apiReqs)
	apiMu.Unlock()
	if reqCount != 1 {
		t.Fatalf("denied upload still reached upstream: %d requests", reqCount)
	}

	// 4. Tool visibility denylist hides the gate tool from mcp.tools and denies mcp.call.
	const hiddenSID = "01a19300-7e92-7073-9bb8-d2ad3126f999"
	n.node.Assistants().Forget(sid, provKey, p)
	hiddenProc := nodeassistant.NewProcess(agentexec.ProcessStart{ID: hiddenSID, Agent: "codex", Cwd: spaceCwd, Cmd: selfCmd}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	hiddenConn := nodeassistant.NewCodexConn(hiddenProc, agentexec.CodexLink{Key: "proc-hidden"}, nil)
	hiddenConn.Opened(hiddenSID, codex.ThreadPermissions{}, nodekit.CodexPolicy{}, "", "", "", false)
	n.node.Assistants().Register(hiddenSID, "proc-hidden", hiddenProc)
	mu.Lock()
	hideTool = true
	beforeHub := hubMCPCalls
	mu.Unlock()
	hiddenTools := dialHookRaw(t, n, map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": hiddenSID})
	if strings.Contains(strings.Join(hookToolNames(hiddenTools), ","), gatedTool) {
		t.Fatalf("hidden gate tool still listed: %v", hookToolNames(hiddenTools))
	}
	hiddenCall := dialHookRaw(t, n, map[string]any{
		"kind":       "mcp.call",
		"name":       gatedTool,
		"args":       map[string]any{"args": []string{"GET", "/me"}},
		"assistant":  true,
		"session_id": hiddenSID,
	})
	mu.Lock()
	afterHub := hubMCPCalls
	hideTool = false
	mu.Unlock()
	if hiddenCall["is_error"] != true || afterHub != beforeHub {
		t.Fatalf("hidden gate tool was not denied locally: res=%v hub=%d->%d", hiddenCall, beforeHub, afterHub)
	}
	n.node.Assistants().Forget(hiddenSID, "proc-hidden", hiddenProc)
	n.node.Assistants().Register(sid, provKey, p)

	// 5. Isolation: guest, narrow tool_set, non-assistant, visitor, router, and local Claude
	//    must neither list nor run the gate tool.
	for _, tc := range []struct {
		name  string
		extra map[string]any
	}{
		{"guest", map[string]any{"guest": true}},
		{"tool_set", map[string]any{"tool_set": "supervise"}},
		{"agent", map[string]any{"assistant": false}},
	} {
		req := map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": sid}
		for k, v := range tc.extra {
			req[k] = v
		}
		if got := hookToolNames(dialHookRaw(t, n, req)); strings.Contains(strings.Join(got, ","), gatedTool) {
			t.Errorf("%s unexpectedly listed %q: %v", tc.name, gatedTool, got)
		}
		callReq := map[string]any{"kind": "mcp.call", "name": gatedTool, "args": map[string]any{"args": []string{"GET", "/me"}}, "assistant": true, "session_id": sid}
		for k, v := range tc.extra {
			callReq[k] = v
		}
		mu.Lock()
		before := hubMCPCalls
		mu.Unlock()
		dialHookRaw(t, n, callReq)
		mu.Lock()
		after := hubMCPCalls
		mu.Unlock()
		if after != before+1 {
			t.Errorf("%s unexpectedly ran local gate tool instead of falling through", tc.name)
		}
	}

	// Swap in an Inbox native Codex process on the same PID: must NOT list or invoke gate tools
	// (even for a rule-allowed GET /me), preserving manager-side Inbox tool refusals.
	n.node.Assistants().Forget(sid, provKey, p)
	const inboxSID = "01a19300-7e92-7073-9bb8-d2ad3126f888"
	inboxProc := nodeassistant.NewProcess(agentexec.ProcessStart{ID: inboxSID, Agent: "codex", Cwd: spaceCwd, Cmd: selfCmd, Origin: modelswitch.OriginInbox}, agentexec.ProcessRun{}, modelswitch.Execution{Origin: modelswitch.OriginInbox}, nil)
	inboxConn := nodeassistant.NewCodexConn(inboxProc, agentexec.CodexLink{Key: "proc-inbox"}, nil)
	inboxConn.Opened(inboxSID, codex.ThreadPermissions{}, nodekit.CodexPolicy{}, "", "", "", false)
	n.node.Assistants().Register(inboxSID, "proc-inbox", inboxProc)
	inboxTools := dialHookRaw(t, n, map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": inboxSID})
	if strings.Contains(strings.Join(hookToolNames(inboxTools), ","), gatedTool) {
		t.Fatalf("inbox native codex unexpectedly listed %q: %v", gatedTool, hookToolNames(inboxTools))
	}
	mu.Lock()
	beforeInboxHub := hubMCPCalls
	mu.Unlock()
	dialHookRaw(t, n, map[string]any{
		"kind": "mcp.call", "name": gatedTool, "args": map[string]any{"args": []string{"GET", "/me"}},
		"assistant": true, "session_id": inboxSID,
	})
	mu.Lock()
	afterInboxHub := hubMCPCalls
	mu.Unlock()
	apiMu.Lock()
	inboxAPIReqs := len(apiReqs)
	apiMu.Unlock()
	if afterInboxHub != beforeInboxHub+1 || inboxAPIReqs != 1 {
		t.Fatalf("inbox native codex bypassed manager refusal on GET /me: hub=%d->%d apiReqs=%d", beforeInboxHub, afterInboxHub, inboxAPIReqs)
	}
	n.node.Assistants().Forget(inboxSID, "proc-inbox", inboxProc)

	// Swap in a local Claude process on the same PID: must NOT list or invoke gate tools.
	claudeProc := nodeassistant.NewProcess(agentexec.ProcessStart{ID: "claude-local-1", Agent: "claude", Cwd: spaceCwd, Cmd: selfCmd}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	n.node.Assistants().Register("claude-local-1", "", claudeProc)
	t.Cleanup(func() { n.node.Assistants().Forget("claude-local-1", "", claudeProc) })
	claudeTools := dialHookRaw(t, n, map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": "claude-local-1"})
	if strings.Contains(strings.Join(hookToolNames(claudeTools), ","), gatedTool) {
		t.Fatalf("local claude unexpectedly listed %q: %v", gatedTool, hookToolNames(claudeTools))
	}
}

func TestNativeCodexBypassPreToolGateHookUploadConfirm(t *testing.T) {
	quietSkills(t)

	var (
		apiMu   sync.Mutex
		apiReqs []struct{ Method, Path, Auth, Body string }
	)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		apiMu.Lock()
		apiReqs = append(apiReqs, struct{ Method, Path, Auth, Body string }{
			r.Method, r.URL.Path, r.Header.Get("Authorization"), string(body),
		})
		apiMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(api.Close)

	skillsDir := filepath.Join(t.TempDir(), "skills")
	t.Setenv("PERSONA_SKILLS_DIR", skillsDir)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	script := filepath.Join(skillsDir, "example", "scripts", "ex.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillsDir, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, script, "#!/bin/sh\nexit 0\n", 0o755)

	gate := proto.CommandGate{
		Command:    "ex",
		Script:     "example/scripts/ex.sh",
		Title:      "Example",
		BaseEnv:    "EXAMPLE_BASE",
		PathPrefix: "/api/v1",
		Env:        map[string]string{"EXAMPLE_BASE": api.URL, "EXAMPLE_TOKEN": "test-token"},
		Auth:       &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"},
		Secret:     []string{"EXAMPLE_TOKEN"},
		Rules:      []proto.LarkRule{{Method: "GET", Path: "/me", Action: "allow"}},
		Tool:       &proto.GateTool{Name: "chat_api", Description: "Run ex."},
	}

	n := startNode(t, nil)
	n.configure()
	mgr := n.managed()
	setLark := func(cfg proto.AssistantLark) {
		mgr.says(cfg)
		n.must("assistant.lark.invalidate", map[string]any{})
	}
	setLark(proto.AssistantLark{Gates: []proto.CommandGate{gate}})

	nodeHome := filepath.Dir(filepath.Dir(n.socket))
	spaceDir := filepath.Join(nodeHome, ".persona", "tracks", "direction-alpha")
	if err := os.MkdirAll(spaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cli := n.installCodex()
	thread := threadAt(writeRollout(t, n.codexHome, codexThread, spaceDir))
	cli.finds("thread/start", thread)
	cli.finds("thread/resume", thread)
	cli.finds("hooks/list", func(params json.RawMessage) any {
		cmd := gateHookCommand(cli.last().Args)
		if cmd == "" {
			return map[string]any{}
		}
		return map[string]any{"data": []any{map[string]any{"hooks": []any{
			map[string]any{
				"key": "gate-here", "eventName": "preToolUse", "matcher": codexhooks.GateMatcher,
				"handlerType": "command", "command": cmd, "currentHash": "sha256:gatehash",
				"enabled": true, "timeoutSec": nodeclient.CodexBoundaryTimeoutSeconds,
				"source": "sessionFlags", "trustStatus": "untrusted",
			},
		}}}}
	})

	// Launch a non-main Space direction leader in bypassPermissions (Full access).
	sendParams := map[string]any{
		"launcher":        "codex",
		"cwd":             spaceDir,
		"text":            "upload video",
		"permission_mode": proto.ModeBypass,
		"origin_known":    true,
	}
	sid := startAssistantReplyOf(t, n.ask("assistant.send", "", sendParams)).SessionID
	n.until("turn started", func() bool { return cli.count("turn/start") == 1 })
	run := cli.last()

	if key := gateHookKey(run.Args); key == "" {
		t.Fatalf("native codex did not receive Bash gate PreToolUse hook: %q", run.Args)
	}
	starts := cli.got("thread/start")
	if len(starts) != 1 ||
		!strings.Contains(starts[0], `"approvalPolicy":"never"`) ||
		!strings.Contains(starts[0], `"sandbox":"danger-full-access"`) ||
		!strings.Contains(starts[0], `"hooks.state":{"gate-here":{"trusted_hash":"sha256:gatehash"}}`) {
		t.Fatalf("thread/start = %v", starts)
	}

	preTool := func(tool, useID, cmd string) nodeclient.CodexBoundaryReply {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"Session": codexThread, "Turn": "turn-1", "Cwd": spaceDir,
			"Tool": tool, "ToolUse": useID, "Input": command(cmd),
		})
		got := n.dial(nodeclient.Request{Kind: nodeclient.CodexBoundaryKind, SessionID: gateHookKey(run.Args), Input: body})
		var reply nodeclient.CodexBoundaryReply
		if err := json.Unmarshal(got, &reply); err != nil || !reply.Known() {
			t.Fatalf("preTool reply %s (%v)", got, err)
		}
		return reply
	}

	// 1. Ordinary Bash and apply_patch pass immediately with 0 cards, even if main WriteBoundary is enforced.
	setLark(proto.AssistantLark{
		Gates:         []proto.CommandGate{gate},
		WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce},
	})
	if r := preTool("Bash", "c-1", "git status"); !r.Allowed() {
		t.Fatalf("ordinary Bash blocked in Space bypass session: %+v", r)
	}
	if r := preTool(applyPatch, "c-2", patch("/tmp/outside.txt")); !r.Allowed() {
		t.Fatalf("apply_patch blocked by main write boundary in Space session: %+v", r)
	}
	if len(mgr.asked()) != 0 {
		t.Fatalf("ordinary commands popped %d cards", len(mgr.asked()))
	}

	// 2. Gated --upload write triggers phone confirmation, mints a one-use grant on approval,
	//    and lets the upload succeed through the live gate proxy ($EXAMPLE_BASE).
	mgr.allows(true)
	if r := preTool("Bash", "c-3", "ex POST /conversations/feed-1/videos --upload /tmp/clip.mp4"); !r.Allowed() {
		t.Fatalf("approved gated --upload blocked: %+v", r)
	}
	if cards := mgr.asked(); len(cards) != 1 || cards[0].SessionID != sid || !cards[0].WriteOperation {
		t.Fatalf("expected 1 write confirmation card for %s, got %+v", sid, cards)
	}
	proxyBase := run.env("EXAMPLE_BASE")
	if proxyBase == "" {
		t.Fatal("EXAMPLE_BASE missing from spawned codex env")
	}
	resp, err := http.Post(proxyBase+"/api/v1/conversations/feed-1/videos", "application/octet-stream", strings.NewReader("video-payload"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approved proxy upload status = %d, want 200", resp.StatusCode)
	}
	apiMu.Lock()
	gotReqs := append([]struct{ Method, Path, Auth, Body string }(nil), apiReqs...)
	apiMu.Unlock()
	if len(gotReqs) != 1 || gotReqs[0].Body != "video-payload" {
		t.Fatalf("upstream requests = %+v", gotReqs)
	}

	// 3. Denied gated --upload rejects with no grant minted; direct proxy call returns 403 mentioning chat_api.
	mgr.allows(false)
	if r := preTool("Bash", "c-4", "ex POST /conversations/feed-1/videos --upload /tmp/clip.mp4"); r.Allowed() {
		t.Fatalf("denied gated --upload was allowed: %+v", r)
	}
	resp2, err := http.Post(proxyBase+"/api/v1/conversations/feed-1/videos", "application/octet-stream", strings.NewReader("video-payload"))
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden || !strings.Contains(string(body2), "chat_api") {
		t.Fatalf("unapproved proxy upload = (%d, %s), want 403 mentioning chat_api", resp2.StatusCode, body2)
	}

	// 4. Older Codex app-server returning method-not-found on hooks/list still opens cleanly.
	t.Run("hooks-list-unsupported", func(t *testing.T) {
		n2 := startNode(t, nil)
		n2.configure()
		mgr2 := n2.managed()
		mgr2.says(proto.AssistantLark{Gates: []proto.CommandGate{gate}})
		n2.must("assistant.lark.invalidate", map[string]any{})
		cli2 := n2.installCodex()
		otherDir := filepath.Join(filepath.Dir(filepath.Dir(n2.socket)), ".persona", "tracks", "direction-beta")
		if err := os.MkdirAll(otherDir, 0o755); err != nil {
			t.Fatal(err)
		}
		const otherThread = "019d0000-0000-7000-8000-00000000b002"
		cli2.finds("thread/start", threadAt(writeRollout(t, n2.codexHome, otherThread, otherDir)))
		cli2.finds("hooks/list", noSuchMethod)
		got := n2.call("assistant.send", map[string]any{
			"launcher":        "codex",
			"cwd":             otherDir,
			"text":            "hello",
			"permission_mode": proto.ModeBypass,
			"origin_known":    true,
		})
		if got.result == "" {
			t.Fatalf("assistant.send failed on codex without hooks/list: %+v", got)
		}
		n2.until("fallback codex turn started", func() bool { return cli2.count("turn/start") == 1 })
	})
}

func TestNativeCodexBypassRuleOnlyCommandGatePolicy(t *testing.T) {
	quietSkills(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("uses unix socket hook")
	}

	n := startNode(t, nil)
	n.configure()
	mgr := n.managed()
	mgr.says(proto.AssistantLark{
		Policy: proto.CommandGatePolicy{
			Rules: []proto.CommandGateRule{
				{
					Name:       "deny-rm",
					Executable: "rm",
					Action:     proto.CommandGateActionDeny,
					Reason:     "blocked by operator rule",
				},
				{
					Name:   "confirm-deploy-prod",
					Prefix: []string{"deploy", "prod"},
					Action: proto.CommandGateActionConfirm,
					Reason: "prod deploy requires phone confirmation",
				},
			},
		},
	})
	n.must("assistant.lark.invalidate", map[string]any{})

	nodeHome := filepath.Dir(filepath.Dir(n.socket))
	mainDir := filepath.Join(nodeHome, ".persona", "assistant")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cli := n.installCodex()
	thread := threadAt(writeRollout(t, n.codexHome, codexThread, mainDir))
	cli.finds("thread/start", thread)
	cli.finds("thread/resume", thread)
	cli.finds("hooks/list", func(params json.RawMessage) any {
		cmd := gateHookCommand(cli.last().Args)
		if cmd == "" {
			return map[string]any{}
		}
		return map[string]any{"data": []any{map[string]any{"hooks": []any{
			map[string]any{
				"key": "gate-here", "eventName": "preToolUse", "matcher": codexhooks.GateMatcher,
				"handlerType": "command", "command": cmd, "currentHash": "sha256:gatehash",
				"enabled": true, "timeoutSec": nodeclient.CodexBoundaryTimeoutSeconds,
				"source": "sessionFlags", "trustStatus": "untrusted",
			},
		}}}}
	})

	sid := startAssistantReplyOf(t, n.ask("assistant.send", "", map[string]any{
		"launcher":        "codex",
		"cwd":             mainDir,
		"text":            "check rule-only command gate",
		"permission_mode": proto.ModeBypass,
		"origin_known":    true,
	})).SessionID
	n.until("turn started", func() bool { return cli.count("turn/start") == 1 })
	run := cli.last()

	hookKey := gateHookKey(run.Args)
	if hookKey == "" {
		t.Fatalf("rule-only command gate did not install Bash PreToolUse hook: %q", run.Args)
	}
	starts := cli.got("thread/start")
	if len(starts) != 1 ||
		!strings.Contains(starts[0], `"approvalPolicy":"never"`) ||
		!strings.Contains(starts[0], `"sandbox":"danger-full-access"`) ||
		!strings.Contains(starts[0], `"hooks.state":{"gate-here":{"trusted_hash":"sha256:gatehash"}}`) {
		t.Fatalf("thread/start = %v", starts)
	}

	preTool := func(useID, cmd string) nodeclient.CodexBoundaryReply {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"Session": codexThread, "Turn": "turn-1", "Cwd": mainDir,
			"Tool": "Bash", "ToolUse": useID, "Input": command(cmd),
		})
		got := n.dial(nodeclient.Request{Kind: nodeclient.CodexBoundaryKind, SessionID: hookKey, Input: body})
		var reply nodeclient.CodexBoundaryReply
		if err := json.Unmarshal(got, &reply); err != nil || !reply.Known() {
			t.Fatalf("preTool reply %s (%v)", got, err)
		}
		return reply
	}

	// 1. Unmatched command passes without prompting.
	if r := preTool("r-1", "git status"); !r.Allowed() {
		t.Fatalf("unmatched Bash blocked in rule-only bypass session: %+v", r)
	}
	if len(mgr.asked()) != 0 {
		t.Fatalf("unmatched command popped %d cards", len(mgr.asked()))
	}

	// 2. Operator deny rule blocks directly with 0 cards.
	if r := preTool("r-2", "rm -rf /tmp/demo"); r.Allowed() {
		t.Fatalf("operator deny rule was bypassed: %+v", r)
	}
	if len(mgr.asked()) != 0 {
		t.Fatalf("operator deny rule popped %d cards", len(mgr.asked()))
	}

	// 3. Operator confirm rule requires phone confirmation: deny blocks, allow passes.
	mgr.allows(false)
	if r := preTool("r-3", "deploy prod"); r.Allowed() {
		t.Fatalf("denied operator confirm rule was allowed: %+v", r)
	}
	if cards := mgr.asked(); len(cards) != 1 || cards[0].SessionID != sid {
		t.Fatalf("expected 1 confirmation card for %s, got %+v", sid, cards)
	}

	mgr.allows(true)
	if r := preTool("r-4", "deploy prod"); !r.Allowed() {
		t.Fatalf("approved operator confirm rule was blocked: %+v", r)
	}
	if cards := mgr.asked(); len(cards) != 2 || cards[1].SessionID != sid {
		t.Fatalf("expected 2 confirmation cards for %s, got %+v", sid, cards)
	}
}

func TestGateProxyPhoneHintScopedToGateToolCallers(t *testing.T) {
	quietSkills(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("uses unix socket and fake CLIs")
	}

	gate := proto.CommandGate{
		Command:    "ex",
		Script:     "example/scripts/ex.sh",
		BaseEnv:    "EXAMPLE_BASE",
		PathPrefix: "/api/v1",
		Env:        map[string]string{"EXAMPLE_BASE": "http://127.0.0.1:18000", "EXAMPLE_TOKEN": "test-token"},
		Auth:       &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"},
		Secret:     []string{"EXAMPLE_TOKEN"},
		Tool:       &proto.GateTool{Name: "chat_api", Description: "Run ex."},
	}

	n := startNode(t, nil)
	n.configure()
	mgr := n.managed()
	mgr.says(proto.AssistantLark{Gates: []proto.CommandGate{gate}})
	n.must("assistant.lark.invalidate", map[string]any{})

	postUnapproved := func(t *testing.T, base string, wantHint bool) {
		t.Helper()
		if base == "" {
			t.Fatal("EXAMPLE_BASE missing from environment")
		}
		resp, err := http.Post(base+"/api/v1/notes", "application/json", strings.NewReader(`{"text":"hi"}`))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status=%d body=%s, want 403", resp.StatusCode, body)
		}
		if got := strings.Contains(string(body), "chat_api"); got != wantHint {
			t.Fatalf("body=%s, mentions chat_api=%v, want %v", body, got, wantHint)
		}
	}

	nodeHome := filepath.Dir(filepath.Dir(n.socket))
	mainDir := filepath.Join(nodeHome, ".persona", "assistant")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(mainDir, ".claude", "skills", "example", "scripts", "ex.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, script, "#!/bin/sh\nexit 0\n", 0o755)

	// 1. Runtime assistant exposes gate tools -> proxy 403 mentions chat_api.
	var runtimeBaseMu sync.Mutex
	var runtimeBase string
	rt := plugin{
		id:   "dsh",
		caps: map[string]bool{"start": true, "send": true, "interrupt": true, "assistant": true, "assistant_environment": true},
		answer: func(_ *pluginConn, method string, raw json.RawMessage) (any, error) {
			var req struct {
				Cwd string            `json:"cwd"`
				Env map[string]string `json:"env"`
			}
			_ = json.Unmarshal(raw, &req)
			if base := req.Env["EXAMPLE_BASE"]; base != "" {
				runtimeBaseMu.Lock()
				runtimeBase = base
				runtimeBaseMu.Unlock()
			}
			if method == "session.start" {
				return map[string]any{
					"session": map[string]any{
						"session_id": "dsh-gate-hint-1", "cwd": req.Cwd, "agent": "dsh", "launcher": "dsh", "status": "idle",
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	}
	n.connect(rt)
	startAssistantReplyOf(t, n.ask("assistant.send", "", map[string]any{"launcher": "dsh", "cwd": mainDir, "text": "hello", "origin_known": true}))
	n.until("runtime env received", func() bool {
		runtimeBaseMu.Lock()
		defer runtimeBaseMu.Unlock()
		return runtimeBase != ""
	})
	runtimeBaseMu.Lock()
	rtBase := runtimeBase
	runtimeBaseMu.Unlock()
	postUnapproved(t, rtBase, true)

	// 2. Native Codex inbox assistant does NOT expose gate tools -> proxy 403 omits chat_api.
	cli := n.installCodex()
	const inboxThread = "019d0000-0000-7000-8000-00000000b099"
	cli.finds("thread/start", threadAt(writeRollout(t, n.codexHome, inboxThread, mainDir)))
	startAssistantReplyOf(t, n.ask("assistant.send", "", map[string]any{
		"launcher": "codex", "cwd": mainDir, "text": "inbox message",
		"origin": modelswitch.OriginInbox, "origin_known": true,
	}))
	n.until("inbox codex turn started", func() bool { return cli.count("turn/start") == 1 })
	postUnapproved(t, cli.last().env("EXAMPLE_BASE"), false)

	// 3. Claude assistant does NOT expose gate tools -> proxy 403 omits chat_api.
	claude := n.installClaude(func(*cliRun, string) {})
	startAssistantReplyOf(t, n.ask("assistant.send", "", map[string]any{"launcher": "claude", "cwd": mainDir, "text": "hello", "origin_known": true}))
	n.until("claude started", func() bool { return len(claude.all()) == 1 })
	postUnapproved(t, claude.last().env("EXAMPLE_BASE"), false)
}
