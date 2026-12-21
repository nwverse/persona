package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func readonlyStatusReply(name, runtimeStatus, toolsError string, tools ...string) map[string]any {
	toolMap := map[string]any{}
	for _, tool := range tools {
		toolMap[tool] = map[string]any{"name": tool, "inputSchema": map[string]any{"type": "object"}}
	}
	return map[string]any{"data": []any{map[string]any{
		"name": name, "runtimeStatus": runtimeStatus, "tools": toolMap, "toolsError": toolsError,
	}}}
}

func codexReadonlyPreparedFixture(t *testing.T) (*Node, *fakeHerdr, string, *remoteFixture, string) {
	t.Helper()
	n, f, cwd, rf, endpoint := codexStartSettingsFixture(t)
	rf.mu.Lock()
	previous := rf.response
	rf.response = func(method string, p map[string]any) (any, bool) {
		if method == "thread/start" {
			return map[string]any{
				"thread": map[string]any{"id": remoteRaw}, "model": "example", "reasoningEffort": "low",
				"sandbox": map[string]any{"type": "readOnly", "networkAccess": true}, "approvalPolicy": "never",
				"serviceTier": p["serviceTier"],
			}, true
		}
		return previous(method, p)
	}
	rf.mu.Unlock()
	return n, f, cwd, rf, endpoint
}

func TestReadonlyReportsHookIsolation(t *testing.T) {
	if !readonlyReportsPlatform(runtime.GOOS) {
		t.Skip("local read-only reporting channel")
	}
	t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "/opt/hooks/launch-hook")

	n, _, _ := startNode(t)
	n.bin = "/example/personad"
	if got := n.readonlyReportsReasonOn("darwin", "codex", []string{"codex"}, proto.ModePlan); got != "launch_hook_active" {
		t.Fatalf("hook active reason = %q, want launch_hook_active", got)
	}
	if n.localReadonlyReports("codex", []string{"codex"}, proto.ModePlan) {
		t.Fatal("hook active local reporting was enabled")
	}

	err := launchHookReadonlyReportTokenGuard([]string{
		"PATH=/usr/bin", nodeclient.ReadonlyReportTokenEnv + "=" + strings.Repeat("a", 64),
		"PERSONA_LAUNCH_EXEC_HOOK=/opt/hooks/launch-hook",
	})
	var guardErr *codexstart.ReadonlyReportStartError
	if !errors.As(err, &guardErr) || guardErr.Reason != "launch_hook_active" {
		t.Fatalf("managed launch hook guard = %v, want ReadonlyReportStartError(launch_hook_active)", err)
	}

	checkNoReporting := func(t *testing.T, grants int) {
		t.Helper()
		if ranReportToken != "" {
			t.Fatal("hook-active start received a reporting token")
		}
		for _, arg := range ran {
			if strings.Contains(arg, "persona_reports") || strings.Contains(arg, nodeclient.ReadonlyReportTokenEnv) {
				t.Fatalf("hook-active argv carried local reporting configuration: %q", ran)
			}
		}
		if grants != 0 {
			t.Fatalf("hook-active start kept %d reporting grants", grants)
		}
	}
	t.Run("terminal start", func(t *testing.T) {
		n, _, cwd, _ := codexStartHerdr(t, 0)
		argv, err := n.codexReadonlyArgs("codex", []string{"codex"}, proto.ModePlan)
		if err != nil {
			t.Fatal(err)
		}
		s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv, modelExecution{}, "Inspect the project", "w1", "", proto.ModePlan)
		if err != nil {
			t.Fatal(err)
		}
		if s == nil || s.SessionID != startThread || s.CodexRoute != codexRouteTerminal {
			t.Fatalf("terminal hook-isolated session = %+v", s)
		}
		n.mu.Lock()
		grants := len(n.readonlyReports)
		n.mu.Unlock()
		checkNoReporting(t, grants)
	})
	t.Run("prepared start skipped", func(t *testing.T) {
		n, f, cwd, rf, _ := codexStartSettingsFixture(t)
		argv, err := n.codexReadonlyArgs("codex", []string{"codex"}, proto.ModePlan)
		if err != nil {
			t.Fatal(err)
		}
		s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv, modelExecution{Model: "example"}, "", "w1", "", proto.ModePlan)
		if err != nil {
			t.Fatal(err)
		}
		if s == nil || s.CodexRoute == codexRouteAppServer {
			t.Fatalf("hook-active session used the app-server route: %+v", s)
		}
		if rf.count("thread/start") != 0 || rf.count("mcpServerStatus/list") != 0 {
			t.Fatalf("hook-active start prepared a shared thread: thread/start=%d status=%d", rf.count("thread/start"), rf.count("mcpServerStatus/list"))
		}
		if len(f.trace("tab.create")) != 1 {
			t.Fatalf("hook-active start did not create its terminal: %v", f.trace("tab.create"))
		}
		n.mu.Lock()
		grants := len(n.readonlyReports)
		n.mu.Unlock()
		checkNoReporting(t, grants)
	})
}

func TestReadonlyReportsPreparedChannelReadiness(t *testing.T) {
	if !readonlyReportsPlatform(runtime.GOOS) {
		t.Skip("local read-only reporting channel")
	}
	allTools := append([]string(nil), assistantwire.ReadonlyReportToolNames...)
	missingLast := allTools[:len(allTools)-1]
	withExtra := append(append([]string(nil), allTools...), "task_plan")

	for _, tc := range []struct {
		name   string
		reply  any
		reason string
	}{
		{"server missing", map[string]any{"data": []any{}}, "prepared_channel_unavailable"},
		{"server status missing", readonlyStatusReply("persona_reports", "", "", allTools...), "prepared_channel_unavailable"},
		{"server disconnected", readonlyStatusReply("persona_reports", "failed", "", allTools...), "prepared_channel_unavailable"},
		{"tool discovery error", readonlyStatusReply("persona_reports", "connected", "discovery failed", allTools...), "prepared_channel_unavailable"},
		{"required tool missing", readonlyStatusReply("persona_reports", "connected", "", missingLast...), "prepared_channel_unavailable"},
		{"unauthorized tool exposed", readonlyStatusReply("persona_reports", "connected", "", withExtra...), "prepared_channel_unavailable"},
		{"status protocol unsupported", &codexError{Code: -32601, Message: "method not found"}, "prepared_channel_unavailable"},
		{"status RPC error", &codexError{Code: -32603, Message: "status unavailable"}, "prepared_channel_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, cwd, rf, _ := codexReadonlyPreparedFixture(t)
			rf.mu.Lock()
			previous := rf.response
			rf.response = func(method string, p map[string]any) (any, bool) {
				if method == "mcpServerStatus/list" {
					return tc.reply, true
				}
				return previous(method, p)
			}
			rf.mu.Unlock()
			argv, err := n.codexReadonlyArgs("codex", []string{"codex"}, proto.ModePlan)
			if err != nil {
				t.Fatal(err)
			}
			e := modelExecution{Model: "example", Effort: "low", CodexEffortFallback: proto.CodexFallbackNotify}
			_, err = n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv, e, "Inspect the project", "w1", "", proto.ModePlan)
			var coded *rpc.Error
			if !errors.As(err, &coded) || coded.Code != codeReadonlyReportChannel {
				t.Fatalf("prepared channel failure = %v, want rpc.Error(%s)", err, codeReadonlyReportChannel)
			}
			var data map[string]any
			if json.Unmarshal(coded.Data, &data) != nil || data["reason"] != tc.reason || data["delivered"] != deliveredNone {
				t.Fatalf("prepared channel failure data = %s", coded.Data)
			}
			if rf.count("thread/start") != 1 || rf.count("mcpServerStatus/list") != 1 {
				t.Fatalf("prepared verification calls: thread/start=%d mcpServerStatus/list=%d err=%v", rf.count("thread/start"), rf.count("mcpServerStatus/list"), err)
			}
			if rf.count("turn/start") != 0 || len(f.trace("tab.create")) != 0 {
				t.Fatal("unexpected activity after channel refusal")
			}
			if rf.count("thread/unsubscribe") != 1 || rf.count("thread/archive") != 0 {
				t.Fatalf("unready prepared thread cleanup: unsubscribe=%d archive=%d", rf.count("thread/unsubscribe"), rf.count("thread/archive"))
			}
			n.mu.Lock()
			grants := len(n.readonlyReports)
			n.mu.Unlock()
			if grants != 0 {
				t.Fatalf("failed prepared start kept %d reporting grants", grants)
			}
		})
	}

	t.Run("unsupported thread/start with explicit effort notification stops before terminal fallback", func(t *testing.T) {
		n, f, cwd, rf, _ := codexReadonlyPreparedFixture(t)
		rf.mu.Lock()
		rf.reject, rf.rejectCode = "thread/start", -32601
		rf.mu.Unlock()
		argv, err := n.codexReadonlyArgs("codex", []string{"codex"}, proto.ModePlan)
		if err != nil {
			t.Fatal(err)
		}
		e := modelExecution{Model: "example", Effort: "low", CodexEffortFallback: proto.CodexFallbackNotify}
		_, err = n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv, e, "Inspect the project", "w1", "", proto.ModePlan)
		var coded *rpc.Error
		if !errors.As(err, &coded) || coded.Code != proto.CodeCodexEffortTerminal {
			t.Fatalf("explicit effort notification = %v, want rpc.Error(%s)", err, proto.CodeCodexEffortTerminal)
		}
		if rf.count("thread/start") != 1 || rf.count("mcpServerStatus/list") != 0 || rf.count("turn/start") != 0 || len(f.trace("tab.create")) != 0 {
			t.Fatalf("unsupported prepared start reached a fallback: %v", f.trace("tab.create"))
		}
		n.mu.Lock()
		grants := len(n.readonlyReports)
		n.mu.Unlock()
		if grants != 0 {
			t.Fatalf("unsupported prepared start kept %d reporting grants", grants)
		}
	})
}

func TestReadonlyReportsPreparedFirstMessageFailureRevokesGrant(t *testing.T) {
	if !readonlyReportsPlatform(runtime.GOOS) {
		t.Skip("local read-only reporting channel")
	}
	n, f, cwd, rf, _ := codexReadonlyPreparedFixture(t)
	rf.mu.Lock()
	previous := rf.response
	rf.response = func(method string, p map[string]any) (any, bool) {
		if method == "turn/start" {
			return &codexError{Code: -32603, Message: "fixture turn failed"}, true
		}
		return previous(method, p)
	}
	rf.mu.Unlock()
	argv, err := n.codexReadonlyArgs("codex", []string{"codex"}, proto.ModePlan)
	if err != nil {
		t.Fatal(err)
	}
	_, err = n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv,
		modelExecution{Model: "example"}, "Inspect the project", "w1", "", proto.ModePlan)
	if err == nil {
		t.Fatal("prepared first-message failure succeeded")
	}
	if rf.count("thread/start") != 1 || rf.count("mcpServerStatus/list") != 1 || rf.count("turn/start") != 1 {
		t.Fatalf("prepared first-message calls: thread/start=%d status=%d turn/start=%d",
			rf.count("thread/start"), rf.count("mcpServerStatus/list"), rf.count("turn/start"))
	}
	starts := rf.sent("thread/start")
	config, _ := starts[0]["config"].(map[string]any)
	env, _ := config["mcp_servers.persona_reports.env"].(map[string]any)
	token, _ := env[nodeclient.ReadonlyReportTokenEnv].(string)
	if len(token) != 64 {
		t.Fatalf("prepared start token length = %d", len(token))
	}
	n.mu.Lock()
	grants := len(n.readonlyReports)
	_, stillGranted := n.readonlyReports[token]
	n.mu.Unlock()
	if grants != 0 || stillGranted {
		t.Fatalf("failed prepared first message kept reporting grants: %d", grants)
	}
	result, ok := n.readonlyReportRPC(t.Context(), sockRequest{
		Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: token,
		Args: json.RawMessage(`{"kind":"done","text":"done"}`),
	}).(proto.ToolResult)
	if !ok || !result.IsError || result.ErrorKind != proto.ToolErrorDeclined {
		t.Fatalf("revoked prepared token result = %+v ok=%v", result, ok)
	}
	_ = f
}

func TestReadonlyReportGrantsFollowConcurrentPaneExit(t *testing.T) {
	if !readonlyReportsPlatform(runtime.GOOS) {
		t.Skip("local read-only reporting channel")
	}
	t.Setenv("PERSONA_HOME", t.TempDir())
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	n, f, home := herdrNode(t)
	fh := withFakeHub(t, n)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	const (
		pane1 = "w1:p2"
		pane2 = "w1:p3"
		sess1 = "50000000-0000-4000-8000-000000000011"
		sess2 = "50000000-0000-4000-8000-000000000012"
	)
	n.panes = map[string]string{pane1: sess1, pane2: sess2}
	both := snapshot(nil, nil, []any{
		agentOf("codex", sess1, proto.StatusWorking, pane1, "w1:t2", "w1", cwd, ""),
		agentOf("codex", sess2, proto.StatusWorking, pane2, "w1:t3", "w1", cwd, ""),
	}, nil)
	f.reply("session.snapshot", both)
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	live1 := n.agents[sess1]
	live2 := n.agents[sess2]
	n.mu.Unlock()
	if live1.PaneID != pane1 || live2.PaneID != pane2 {
		t.Fatalf("fixture live agents: %+v %+v", live1, live2)
	}
	token1, err := n.issueReadonlyReports()
	if err != nil {
		t.Fatal(err)
	}
	token2, err := n.issueReadonlyReports()
	if err != nil {
		t.Fatal(err)
	}
	n.bindReadonlyReports(token1, pane1, sess1)
	n.bindReadonlyReports(token2, pane2, sess2)
	report := func(token string) proto.ToolResult {
		res, ok := n.readonlyReportRPC(t.Context(), sockRequest{
			Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: token,
			Args: json.RawMessage(`{"kind":"progress","text":"working"}`),
		}).(proto.ToolResult)
		if !ok {
			t.Fatalf("report for token %.8s was not a ToolResult", token)
		}
		return res
	}
	if res := report(token1); res.IsError {
		t.Fatalf("first pane report refused: %+v", res)
	}
	if res := report(token2); res.IsError {
		t.Fatalf("second pane report refused: %+v", res)
	}
	fh.mu.Lock()
	reportedSessions := map[string]bool{}
	for _, call := range fh.mcp {
		if call["method"] != "mcp.call" {
			continue
		}
		if sid, _ := call["session_id"].(string); sid != "" {
			reportedSessions[sid] = true
		}
	}
	fh.mu.Unlock()
	if !reportedSessions[sess1] || !reportedSessions[sess2] || len(reportedSessions) != 2 {
		t.Fatalf("concurrent reports were not scoped to their own sessions: %v", reportedSessions)
	}
	// The second pane exits naturally: only its agent disappears from the
	// host snapshot, while its retired pane binding remains in n.panes.
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agentOf("codex", sess1, proto.StatusWorking, pane1, "w1:t2", "w1", cwd, ""),
	}, nil))
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	_, firstLive := n.agents[sess1]
	_, secondLive := n.agents[sess2]
	_, firstGranted := n.readonlyReports[token1]
	_, secondGranted := n.readonlyReports[token2]
	panes := map[string]string{pane1: n.panes[pane1], pane2: n.panes[pane2]}
	n.mu.Unlock()
	if !firstLive || secondLive || !firstGranted || secondGranted {
		t.Fatalf("exit revocation states: live1=%v live2=%v grant1=%v grant2=%v panes=%v", firstLive, secondLive, firstGranted, secondGranted, panes)
	}
	if panes[pane2] != sess2 {
		t.Fatalf("fixture did not keep the retired pane binding: %v", panes)
	}
	if res := report(token2); !res.IsError || res.ErrorKind != proto.ToolErrorDeclined || !strings.Contains(res.Content[0].Text, "read-only report grant") {
		t.Fatalf("exited pane report = %+v", res)
	}
	if res := report(token1); res.IsError {
		t.Fatalf("unrelated pane report was revoked: %+v", res)
	}
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	grants := len(n.readonlyReports)
	n.mu.Unlock()
	if grants != 0 {
		t.Fatalf("remaining pane exit kept %d grants", grants)
	}
	if res := report(token1); !res.IsError || res.ErrorKind != proto.ToolErrorDeclined {
		t.Fatalf("remaining pane report after exit = %+v", res)
	}
}

func attachReadonlyTestHub(t *testing.T, n *Node, answer func(string, json.RawMessage) (any, error, bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	peer := rpc.New("n", n2hW)
	peer.OnRequest = n.handle
	n.peer = peer
	hub := rpc.New("h", h2nW)
	hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if answer != nil {
			if res, err, handled := answer(method, params); handled {
				return res, err
			}
		}
		return nil, errors.New("unexpected hub call " + method)
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() {
		cancel()
		_ = n2hW.Close()
		_ = h2nW.Close()
	})
}

func TestReadonlyReportGrantRevokedBySessionClose(t *testing.T) {
	if !readonlyReportsPlatform(runtime.GOOS) {
		t.Skip("local read-only reporting channel")
	}
	t.Setenv("PERSONA_HOME", t.TempDir())
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	n, f, home := herdrNode(t)
	attachReadonlyTestHub(t, n, func(method string, params json.RawMessage) (any, error, bool) {
		switch method {
		case "state.load":
			var p struct {
				StopSessionID string `json:"stop_session_id"`
			}
			_ = json.Unmarshal(params, &p)
			sessions := map[string]any{}
			if st, ok := n.state.get(p.StopSessionID); ok {
				sessions[p.StopSessionID] = map[string]any{"stop_cause": st.StopCause, "stop_cause_at": st.StopCauseAt}
			}
			return map[string]any{"sessions": sessions}, nil, true
		case "mcp.call":
			return proto.TextResult("ok", false), nil, true
		}
		return nil, nil, false
	})
	cwd := mkdir(t, filepath.Join(home, "proj"))
	const (
		pane    = "w1:p2"
		session = "50000000-0000-4000-8000-000000000021"
	)
	n.panes = map[string]string{pane: session}
	n.state.put(session, sessionState{Launcher: "codex", Cwd: cwd, Pane: pane})
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agentOf("codex", session, proto.StatusWorking, pane, "w1:t2", "w1", cwd, ""),
	}, nil))
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	token, err := n.issueReadonlyReports()
	if err != nil {
		t.Fatal(err)
	}
	n.bindReadonlyReports(token, pane, session)
	if res, ok := n.readonlyReportRPC(t.Context(), sockRequest{
		Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: token,
		Args: json.RawMessage(`{"kind":"progress","text":"working"}`),
	}).(proto.ToolResult); !ok || res.IsError {
		t.Fatalf("bound report = %+v ok=%v", res, ok)
	}
	if _, err := request(t, n, "session.close", map[string]any{"session_id": session}); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	_, stillGranted := n.readonlyReports[token]
	n.mu.Unlock()
	if stillGranted {
		t.Fatal("session.close kept the reporting grant")
	}
	res, ok := n.readonlyReportRPC(t.Context(), sockRequest{
		Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: token,
		Args: json.RawMessage(`{"kind":"progress","text":"late"}`),
	}).(proto.ToolResult)
	if !ok || !res.IsError || res.ErrorKind != proto.ToolErrorDeclined {
		t.Fatalf("report after session.close = %+v ok=%v", res, ok)
	}
	if len(f.trace("pane.close", "tab.close")) == 0 {
		t.Fatal("session.close did not close the pane")
	}
}

func TestReadonlyReportGrantInvalidatedAcrossNodeGenerations(t *testing.T) {
	if !readonlyReportsPlatform(runtime.GOOS) {
		t.Skip("local read-only reporting channel")
	}
	t.Setenv("PERSONA_HOME", t.TempDir())
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	const (
		pane    = "w1:p2"
		session = "50000000-0000-4000-8000-000000000031"
	)
	seed := func(n *Node) {
		n.panes = map[string]string{pane: session}
		n.agents = map[string]host.Agent{session: {Agent: "codex", PaneID: pane}}
		n.state.Sessions[session] = sessionState{TodoCreationID: "todo_example"}
	}
	allowHub := func(hub *runtimeHub) {
		hub.mu.Lock()
		hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
			if method == "mcp.call" {
				return proto.TextResult("ok", false), nil, true
			}
			return nil, nil, false
		}
		hub.mu.Unlock()
	}
	oldNode, oldHub := runtimeNode(t)
	seed(oldNode)
	allowHub(oldHub)
	oldToken, err := oldNode.issueReadonlyReports()
	if err != nil {
		t.Fatal(err)
	}
	oldNode.bindReadonlyReports(oldToken, pane, session)

	nextNode, nextHub := runtimeNode(t)
	seed(nextNode)
	allowHub(nextHub)
	result, ok := nextNode.readonlyReportRPC(t.Context(), sockRequest{
		Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: oldToken,
		Args: json.RawMessage(`{"kind":"progress","text":"after restart"}`),
	}).(proto.ToolResult)
	if !ok || !result.IsError || result.ErrorKind != proto.ToolErrorDeclined || !strings.Contains(result.Content[0].Text, "stale after a node restart") {
		t.Fatalf("old-generation token result = %+v ok=%v", result, ok)
	}
	freshToken, err := nextNode.issueReadonlyReports()
	if err != nil {
		t.Fatal(err)
	}
	if freshToken == oldToken || nextNode.readonlyEpoch == "" || !strings.HasPrefix(freshToken, nextNode.readonlyEpoch) {
		t.Fatalf("fresh token %.16s did not start with a new generation epoch %q", freshToken, nextNode.readonlyEpoch)
	}
	nextNode.bindReadonlyReports(freshToken, pane, session)
	if res, ok := nextNode.readonlyReportRPC(t.Context(), sockRequest{
		Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: freshToken,
		Args: json.RawMessage(`{"kind":"progress","text":"fresh"}`),
	}).(proto.ToolResult); !ok || res.IsError {
		t.Fatalf("fresh-generation report = %+v ok=%v", res, ok)
	}

	t.Run("connection generation shutdown revokes grants", func(t *testing.T) {
		connNode, _ := runtimeNode(t)
		seed(connNode)
		connNode.codices = newCodexRegistry()
		connNode.codices.scan = func() []codexProcess { return nil }
		connNode.codices.checked = func() ([]codexProcess, bool) { return nil, true }
		token, err := connNode.issueReadonlyReports()
		if err != nil {
			t.Fatal(err)
		}
		connNode.bindReadonlyReports(token, pane, session)
		err = connNode.Serve(context.Background(), strings.NewReader(""), io.Discard, nil)
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("short Serve returned %v", err)
		}
		connNode.mu.Lock()
		grants := len(connNode.readonlyReports)
		connNode.mu.Unlock()
		if grants != 0 {
			t.Fatalf("Serve return kept %d reporting grants", grants)
		}
		res, ok := connNode.readonlyReportRPC(t.Context(), sockRequest{
			Kind: "mcp.call", Name: "report_to_supervisor", ReadonlyReportToken: token,
			Args: json.RawMessage(`{"kind":"progress","text":"after connection end"}`),
		}).(proto.ToolResult)
		if !ok || !res.IsError || res.ErrorKind != proto.ToolErrorDeclined {
			t.Fatalf("connection-end token result = %+v ok=%v", res, ok)
		}
	})
}

func TestReadonlyReportPeerTrustedRequiresNodeExecutableAndMCPArgv(t *testing.T) {
	n, _ := runtimeNode(t)
	n.bin = os.Args[0]
	previous := inspectReadonlyReportPeer
	t.Cleanup(func() { inspectReadonlyReportPeer = previous })
	for _, tc := range []struct {
		name string
		peer readonlyReportPeerInfo
		want bool
	}{
		{"node mcp helper", readonlyReportPeerInfo{execPath: os.Args[0], argv: []string{os.Args[0], "mcp"}}, true},
		{"spoofed argv0", readonlyReportPeerInfo{execPath: "/bin/not-node", argv: []string{os.Args[0], "mcp"}}, false},
		{"wrong executable", readonlyReportPeerInfo{execPath: "/bin/not-node", argv: []string{"/bin/not-node", "mcp"}}, false},
		{"wrong arguments", readonlyReportPeerInfo{execPath: os.Args[0], argv: []string{os.Args[0]}}, false},
		{"extra arguments", readonlyReportPeerInfo{execPath: os.Args[0], argv: []string{os.Args[0], "mcp", "extra"}}, false},
		{"other subcommand", readonlyReportPeerInfo{execPath: os.Args[0], argv: []string{os.Args[0], "launch"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inspectReadonlyReportPeer = func(int) (readonlyReportPeerInfo, error) { return tc.peer, nil }
			if got := n.readonlyReportPeerTrusted(4242); got != tc.want {
				t.Fatalf("readonlyReportPeerTrusted = %v, want %v", got, tc.want)
			}
		})
	}
}
