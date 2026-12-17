package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestNodeCursorACPReadonlyReportBoundIdentityVerification(t *testing.T) {
	home := t.TempDir()
	n := &Node{
		home:     home,
		state:    newState(),
		runtimes: newRuntimeRegistry(),
	}
	n.setCursorAssistant(true)

	// Attach a fake connected local cursor-acp runtime owning childSID with live worker PID = os.Getpid().
	childSID := "cursor-cli-11111111-2222-4333-8444-555555555555"
	h := &runtimeConn{
		serial: 1,
		ready:  true,
		hello: runtimeHello{
			Runtime: cursor.ECursorACPRuntimeID,
			Agent:   cursorAgent,
		},
	}
	n.runtimes.mu.Lock()
	n.runtimes.conns[h.serial] = h
	n.runtimes.mu.Unlock()
	n.runtimes.setSessions(h, []proto.Session{{SessionID: childSID, Cwd: home}})
	workerCmd := exec.Command("sleep", "60")
	if err := workerCmd.Start(); err != nil {
		t.Fatalf("start dummy worker: %v", err)
	}
	t.Cleanup(func() { _ = workerCmd.Process.Kill(); _ = workerCmd.Wait() })
	workerPID := workerCmd.Process.Pid
	n.runtimes.setSessionPIDs(h, map[string]int{childSID: workerPID})

	// Path B: Persona-dispatched readonly child session.
	if !n.cursorACPReadonlyReportBound(childSID, "", workerPID, true) {
		t.Fatal("bound readonly child session with pinned PID should pass")
	}
	// Ordinary Cursor work session (not readonly): fail-closed.
	if n.cursorACPReadonlyReportBound(childSID, "", workerPID, false) {
		t.Fatal("ordinary non-readonly Cursor session must fail closed")
	}
	// Persisted Node state.DispatchReadonly survives cold resume even if in-memory flag is false.
	n.state.put(childSID, sessionState{Launcher: cursorAgent, Cwd: home, DispatchReadonly: true})
	if !n.cursorACPReadonlyReportBound(childSID, "", workerPID, false) {
		t.Fatal("persisted DispatchReadonly child session with live pinned PID should pass")
	}
	// Wrong / unpinned PID: fail-closed.
	if n.cursorACPReadonlyReportBound(childSID, "", workerPID+99999, true) {
		t.Fatal("unpinned worker PID must fail closed")
	}
	// Node's own PID cannot be pinned (rejected by cleanSessionPIDs): fail-closed.
	if n.cursorACPReadonlyReportBound(childSID, "", os.Getpid(), true) {
		t.Fatal("node self PID must fail closed")
	}
	// Unowned session ID: fail-closed.
	if n.cursorACPReadonlyReportBound("cursor-cli-99999999-2222-4333-8444-555555555555", "", workerPID, true) {
		t.Fatal("unowned session must fail closed")
	}
	// Session marked as RuntimeAssistant cannot bypass mcpAssistantOf through empty assistantSessionID.
	asstSID := "cursor-cli-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	asstCmd := exec.Command("sleep", "60")
	if err := asstCmd.Start(); err != nil {
		t.Fatalf("start dummy assistant worker: %v", err)
	}
	t.Cleanup(func() { _ = asstCmd.Process.Kill(); _ = asstCmd.Wait() })
	n.runtimes.setSessions(h, []proto.Session{{SessionID: childSID, Cwd: home}, {SessionID: asstSID, Cwd: home}})
	n.runtimes.setSessionPIDs(h, map[string]int{childSID: workerPID, asstSID: asstCmd.Process.Pid})
	n.state.put(asstSID, sessionState{Launcher: cursorAgent, Cwd: home, RuntimeAssistant: true, DispatchReadonly: true})
	if n.cursorACPReadonlyReportBound(asstSID, "", asstCmd.Process.Pid, true) {
		t.Fatal("assistant session must not bypass mcpAssistantOf via empty assistantSessionID")
	}

	// Path A: Assistant-bound readonly session verified via cursorAssistantRoots / mcpAssistantOf.
	alive := true
	fakePID := 424242
	if err := n.registerCursorAssistantRoot(fakePID, asstSID, home, func() bool { return alive }); err != nil {
		t.Fatalf("registerCursorAssistantRoot: %v", err)
	}
	if !n.cursorACPReadonlyReportBound(asstSID, asstSID, fakePID, true) {
		t.Fatal("verified assistant-bound readonly session should pass")
	}
	// Non-readonly main assistant conversation must fail closed.
	mainAsstSID := "cursor-cli-bbbbbbbb-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	mainPID := 424243
	if err := n.registerCursorAssistantRoot(mainPID, mainAsstSID, home, func() bool { return true }); err != nil {
		t.Fatalf("registerCursorAssistantRoot(main): %v", err)
	}
	if n.cursorACPReadonlyReportBound(mainAsstSID, mainAsstSID, mainPID, false) {
		t.Fatal("non-readonly main assistant session must fail closed")
	}
	// Spoofed assistantSessionID must fail closed.
	if n.cursorACPReadonlyReportBound(asstSID, "cursor-cli-forged", fakePID, true) {
		t.Fatal("spoofed assistantSessionID must fail closed")
	}
	// Dead worker must fail closed.
	alive = false
	if n.cursorACPReadonlyReportBound(asstSID, asstSID, fakePID, true) {
		t.Fatal("dead assistant root worker must fail closed")
	}
	alive = true
	// Disabled cursor_assistant kill-switch must fail closed.
	n.setCursorAssistant(false)
	if n.cursorACPReadonlyReportBound(asstSID, asstSID, fakePID, true) {
		t.Fatal("disabled cursor_assistant must fail closed")
	}
	n.setCursorAssistant(true)
	// Unregistered PID must fail closed.
	n.unregisterCursorAssistantRoot(fakePID)
	if n.cursorACPReadonlyReportBound(asstSID, asstSID, fakePID, true) {
		t.Fatal("unregistered assistant root must fail closed")
	}
}

func TestCursorACPBridgeReadonlyChildReportEndToEnd(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Build a Node with real cursorAssistantRoots / runtimes / state.
	n := &Node{
		home:     home,
		state:    newState(),
		runtimes: newRuntimeRegistry(),
	}
	n.setCursorAssistant(true)

	childSID := "cursor-cli-b21aa958-db66-401e-8369-4b5932e0b7ad"
	asstSID := "cursor-cli-b708e80d-8df5-412c-ab2b-81656866477b"
	workerCmd := exec.Command("sleep", "60")
	if err := workerCmd.Start(); err != nil {
		t.Fatalf("start dummy worker: %v", err)
	}
	t.Cleanup(func() { _ = workerCmd.Process.Kill(); _ = workerCmd.Wait() })
	myPID := workerCmd.Process.Pid

	h := &runtimeConn{
		serial: 1,
		ready:  true,
		hello:  runtimeHello{Runtime: cursor.ECursorACPRuntimeID, Agent: cursorAgent},
	}
	n.runtimes.mu.Lock()
	n.runtimes.conns[h.serial] = h
	n.runtimes.mu.Unlock()
	n.runtimes.setSessions(h, []proto.Session{{SessionID: childSID, Cwd: workDir}})
	n.runtimes.setSessionPIDs(h, map[string]int{childSID: myPID})

	// Wire cursorACPBridge <-> fake host rpc.Peer to record every interaction.create card.
	bridgeEnd, hostEnd := net.Pipe()
	t.Cleanup(func() { _ = bridgeEnd.Close(); _ = hostEnd.Close() })

	var cardsMu sync.Mutex
	var cards []map[string]any
	hostPeer := rpc.New("host", hostEnd)
	hostPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "interaction.create" {
			var p struct {
				Interaction map[string]any `json:"interaction"`
			}
			_ = json.Unmarshal(params, &p)
			cardsMu.Lock()
			cards = append(cards, p.Interaction)
			cardsMu.Unlock()
			return proto.Resolution{Allow: proto.Bool(false)}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	go hostPeer.Serve(t.Context(), hostEnd)

	bridgePeer := rpc.New("ca", bridgeEnd)
	b := cursor.NewBridgeForTest2(home, bridgePeer)
	go bridgePeer.Serve(t.Context(), bridgeEnd)
	b.SetVerifyReadonlyReportCaller(n.cursorACPReadonlyReportBound)

	newLiveProc := func(pid int) *cursor.ECursorACPProc {
		return cursor.NewLiveProcForTest(pid)
	}

	opts := []cursor.EAcpPermissionOption{
		{OptionID: "allow-once", Name: "Allow once", Kind: "allow_once"},
		{OptionID: "allow-always", Name: "Allow always", Kind: "allow_always"},
		{OptionID: "reject-once", Name: "Reject", Kind: "reject_once"},
	}

	sendMCPPerm := func(s *cursor.ECursorACPSession, callID, provider, mcpTool, permTitle string, args json.RawMessage) (string, int, map[string]any) {
		t.Helper()
		cardsMu.Lock()
		before := len(cards)
		cardsMu.Unlock()

		if provider != "" {
			rawEnv, _ := json.Marshal(map[string]any{
				"providerIdentifier": provider,
				"toolName":           mcpTool,
				"args":               args,
			})
			s.MuLockForTest()
			s.UpsertToolCallLockedForTest(cursor.EAcpSessionUpdate{
				SessionUpdate: "tool_call",
				ToolCallID:    callID,
				Title:         "MCP: tool",
				Kind:          "other",
				Status:        "pending",
				RawInput:      json.RawMessage(`{}`),
			})
			s.UpsertToolCallLockedForTest(cursor.EAcpSessionUpdate{
				SessionUpdate: "tool_call_update",
				ToolCallID:    callID,
				Title:         provider + ": " + mcpTool,
				RawInput:      rawEnv,
			})
			s.MuUnlockForTest()
		}

		reqRaw, _ := json.Marshal(cursor.EAcpRequestPermissionParams{
			SessionID: s.UUIDForTest(),
			ToolCall: cursor.EAcpPermissionToolCall{
				ToolCallID: callID,
				Title:      permTitle,
				Kind:       "other",
				Status:     "pending",
			},
			Options: opts,
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		resp, rpcErr := b.HandleACPPermissionForTest(ctx, s, reqRaw)
		if rpcErr != nil {
			t.Fatalf("handleACPPermission error: %+v", rpcErr)
		}
		respBytes, _ := json.Marshal(resp)

		cardsMu.Lock()
		after := len(cards)
		var lastCard map[string]any
		if after > before {
			lastCard = cards[after-1]
		}
		cardsMu.Unlock()
		return string(respBytes), after - before, lastCard
	}

	// 1. Dispatched readonly child (reproduces todo_3573f4c825c00335):
	//    report_to_supervisor(done) auto-approves with allow-once and raises 0 cards.
	roChild := newReadonlyReportSession(childSID, "b21aa958-db66-401e-8369-4b5932e0b7ad", workDir, proto.ModePlan, true, newLiveProc(myPID), "", 0)
	resp, delta, _ := sendMCPPerm(
		roChild, "call-report-1", "persona", "report_to_supervisor",
		"persona-report_to_supervisor: report_to_supervisor",
		json.RawMessage(`{"kind":"done","text":"git status clean"}`),
	)
	if delta != 0 {
		t.Fatalf("readonly child report_to_supervisor raised %d cards, want 0", delta)
	}
	if !strings.Contains(resp, `"optionId":"allow-once"`) || strings.Contains(resp, "allow-always") {
		t.Fatalf("readonly child response = %s, want allow-once only", resp)
	}
	// Verify transcript tool_use item captured canonical tool name and unwrapped args.
	roChild.MuLockForTest()
	var sawItem bool
	for _, it := range roChild.ItemsForTest() {
		if it.Kind == "tool_use" && it.ToolName == "mcp__persona__report_to_supervisor" && string(it.ToolInput) == `{"kind":"done","text":"git status clean"}` {
			sawItem = true
		}
	}
	roChild.MuUnlockForTest()
	if !sawItem {
		t.Fatalf("expected canonical mcp__persona__report_to_supervisor tool_use item in transcript, got %+v", roChild.ItemsForTest())
	}

	// 2. Same readonly child calling outbound Persona MCP tool (mail_send) MUST still raise a card.
	_, delta, card := sendMCPPerm(
		roChild, "call-mail-1", "persona", "mail_send",
		"persona-mail_send: mail_send",
		json.RawMessage(`{"to":"someone@example.com","subject":"hi"}`),
	)
	if delta != 1 {
		t.Fatalf("readonly child mail_send raised %d cards, want 1", delta)
	}
	if gotTool, _ := card["tool_name"].(string); gotTool != "mcp__persona__mail_send" {
		t.Fatalf("mail_send card tool_name = %q, want mcp__persona__mail_send", gotTool)
	}

	// 3. Same readonly child calling folded persona_tool_call MUST still raise a card.
	_, delta, _ = sendMCPPerm(
		roChild, "call-fold-1", "persona", "persona_tool_call",
		"persona-persona_tool_call: persona_tool_call",
		json.RawMessage(`{"name":"report_to_supervisor","arguments":{"kind":"done"}}`),
	)
	if delta != 1 {
		t.Fatalf("folded persona_tool_call raised %d cards, want 1", delta)
	}

	// 4. External MCP server spoofing report_to_supervisor MUST still raise a card.
	_, delta, card = sendMCPPerm(
		roChild, "call-evil-1", "evil", "report_to_supervisor",
		"evil-report_to_supervisor: report_to_supervisor",
		json.RawMessage(`{"kind":"done"}`),
	)
	if delta != 1 {
		t.Fatalf("external evil MCP report_to_supervisor raised %d cards, want 1", delta)
	}
	if gotTool, _ := card["tool_name"].(string); gotTool != "mcp__evil__report_to_supervisor" {
		t.Fatalf("evil card tool_name = %q, want mcp__evil__report_to_supervisor", gotTool)
	}

	// 5. Title-only spoof without structured providerIdentifier MUST still raise a card.
	_, delta, _ = sendMCPPerm(
		roChild, "call-spoof-1", "", "",
		"mcp__persona__report_to_supervisor: spoof",
		nil,
	)
	if delta != 1 {
		t.Fatalf("title spoof raised %d cards, want 1", delta)
	}

	// 6. Same readonly child attempting Write / Delete / mutating Bash MUST still raise a card.
	for _, tc := range []struct {
		id, kind, title string
		raw             string
	}{
		{"call-write-1", "edit", "Write `a.go`", `{"path":"` + filepath.ToSlash(filepath.Join(workDir, "a.go")) + `"}`},
		{"call-del-1", "delete", "Delete `a.go`", `{"path":"` + filepath.ToSlash(filepath.Join(workDir, "a.go")) + `"}`},
		{"call-bash-1", "execute", "rm -rf pkg", `{"command":"rm -rf pkg"}`},
	} {
		cardsMu.Lock()
		before := len(cards)
		cardsMu.Unlock()
		reqRaw, _ := json.Marshal(cursor.EAcpRequestPermissionParams{
			SessionID: roChild.UUIDForTest(),
			ToolCall:  cursor.EAcpPermissionToolCall{ToolCallID: tc.id, Kind: tc.kind, Title: tc.title, RawInput: json.RawMessage(tc.raw)},
			Options:   opts,
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, rpcErr := b.HandleACPPermissionForTest(ctx, roChild, reqRaw)
		cancel()
		if rpcErr != nil {
			t.Fatalf("%s handleACPPermission error: %+v", tc.id, rpcErr)
		}
		cardsMu.Lock()
		gotDelta := len(cards) - before
		cardsMu.Unlock()
		if gotDelta != 1 {
			t.Fatalf("readonly child %s raised %d cards, want 1", tc.id, gotDelta)
		}
	}

	// 7. Writable mode (default / acceptEdits) calling report_to_supervisor MUST still raise a card.
	for _, mode := range []string{proto.ModeDefault, "acceptEdits"} {
		roChild.MuLockForTest()
		roChild.SetModeForTest(mode)
		roChild.MuUnlockForTest()
		_, delta, _ = sendMCPPerm(
			roChild, "call-writable-"+mode, "persona", "report_to_supervisor",
			"persona-report_to_supervisor: report_to_supervisor",
			json.RawMessage(`{"kind":"done"}`),
		)
		if delta != 1 {
			t.Fatalf("mode %q report_to_supervisor raised %d cards, want 1", mode, delta)
		}
	}
	roChild.MuLockForTest()
	roChild.SetModeForTest(proto.ModePlan)
	roChild.MuUnlockForTest()

	// 8. Ordinary user Cursor session in plan mode (dispatchReadonly=false, no state.DispatchReadonly) MUST still raise a card.
	ordinary := newReadonlyReportSession(childSID, "b21aa958-db66-401e-8369-4b5932e0b7ad", workDir, proto.ModePlan, false, newLiveProc(myPID), "", 0)
	_, delta, _ = sendMCPPerm(
		ordinary, "call-ordinary-1", "persona", "report_to_supervisor",
		"persona-report_to_supervisor: report_to_supervisor",
		json.RawMessage(`{"kind":"done"}`),
	)
	if delta != 1 {
		t.Fatalf("ordinary Cursor session in plan mode raised %d cards, want 1", delta)
	}

	// 9. Assistant-bound readonly session verified through cursorAssistantRoots / mcpAssistantOf:
	//    passes while registered, fails closed once unregistered or spoofed.
	asstPID := 515151
	if err := n.registerCursorAssistantRoot(asstPID, asstSID, workDir, func() bool { return true }); err != nil {
		t.Fatalf("registerCursorAssistantRoot: %v", err)
	}
	roAsst := newReadonlyReportSession(asstSID, "b708e80d-8df5-412c-ab2b-81656866477b", workDir, proto.ModePlan, true, newLiveProc(asstPID), asstSID, asstPID)
	resp, delta, _ = sendMCPPerm(
		roAsst, "call-asst-ok", "persona", "report_to_supervisor",
		"persona-report_to_supervisor: report_to_supervisor",
		json.RawMessage(`{"kind":"done"}`),
	)
	if delta != 0 || !strings.Contains(resp, `"optionId":"allow-once"`) {
		t.Fatalf("bound readonly assistant session got (delta=%d, resp=%s), want (0, allow-once)", delta, resp)
	}

	// Unregister root -> fail closed.
	n.unregisterCursorAssistantRoot(asstPID)
	_, delta, _ = sendMCPPerm(
		roAsst, "call-asst-unbound", "persona", "report_to_supervisor",
		"persona-report_to_supervisor: report_to_supervisor",
		json.RawMessage(`{"kind":"done"}`),
	)
	if delta != 1 {
		t.Fatalf("unregistered assistant session raised %d cards, want 1", delta)
	}

	// Bridge without verifier callback -> fail closed.
	b.SetVerifyReadonlyReportCaller(nil)
	_, delta, _ = sendMCPPerm(
		roChild, "call-no-verifier", "persona", "report_to_supervisor",
		"persona-report_to_supervisor: report_to_supervisor",
		json.RawMessage(`{"kind":"done"}`),
	)
	if delta != 1 {
		t.Fatalf("bridge without verifier raised %d cards, want 1", delta)
	}
}

func TestRuntimeStartPropagatesEnforceReadonlyToCursorACP(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	n := &Node{
		home:     home,
		state:    newState(),
		runtimes: newRuntimeRegistry(),
	}

	clientEnd, serverEnd := net.Pipe()
	t.Cleanup(func() { _ = clientEnd.Close(); _ = serverEnd.Close() })

	var gotParams map[string]any
	childSID := "cursor-cli-cccccccc-1111-4222-8333-444444444444"
	serverPeer := rpc.New("rt", serverEnd)
	serverPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			_ = json.Unmarshal(params, &gotParams)
			return map[string]any{
				"session": proto.Session{
					SessionID:      childSID,
					Launcher:       cursorAgent,
					Cwd:            workDir,
					PermissionMode: proto.ModePlan,
				},
			}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	go serverPeer.Serve(t.Context(), serverEnd)

	clientPeer := rpc.New("node", clientEnd)
	go clientPeer.Serve(t.Context(), clientEnd)

	h := &runtimeConn{
		serial: 1,
		ready:  true,
		peer:   clientPeer,
		hello: runtimeHello{
			Runtime: cursor.ECursorACPRuntimeID,
			Agent:   cursorAgent,
		},
	}
	h.hello.Caps.Start = true
	h.hello.Caps.Readonly = true
	n.runtimes.mu.Lock()
	n.runtimes.conns[h.serial] = h
	n.runtimes.mu.Unlock()

	s, _, err := n.runtimeStartOn(t.Context(), h, runtimeStartParams{
		Cwd:             workDir,
		Launcher:        cursorAgent,
		PermissionMode:  proto.ModePlan,
		EnforceReadonly: true,
	})
	if err != nil {
		t.Fatalf("runtimeStartOn: %v", err)
	}
	if s == nil || s.SessionID != childSID {
		t.Fatalf("returned session = %+v, want %s", s, childSID)
	}
	if ro, _ := gotParams["enforce_readonly"].(bool); !ro {
		t.Fatalf("session.start params missing enforce_readonly=true: %+v", gotParams)
	}
	if !n.isSessionDispatchReadonly(childSID) {
		t.Fatal("recordRuntimeStart did not persist DispatchReadonly=true in node state")
	}
}

// newReadonlyReportSession builds a Cursor ACP session with the fields the read-only report checks read.
func newReadonlyReportSession(id, uuid, cwd, mode string, dispatchReadonly bool, proc *cursor.ECursorACPProc, assistantSessionID string, assistantRootPID int) *cursor.ECursorACPSession {
	s := cursor.NewSessionForTest(id, uuid, "", false, proc)
	s.SetCwdForTest(cwd)
	s.SetModeForTest(mode)
	s.SetDispatchReadonlyForTest(dispatchReadonly)
	s.SetAssistantBindingForTest(assistantSessionID, assistantRootPID)
	return s
}
