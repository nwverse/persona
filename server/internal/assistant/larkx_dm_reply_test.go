//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/proto"
)

func larkxDMTestService(t *testing.T, mode string) (*Service, *fleetTest, *larkxDMRecord) {
	t.Helper()
	ft := newFleetTest(t)
	ft.f.hello.Assistant = assistantwire.Placement{MachineID: "mac", Machines: []string{"mac"}}
	ft.f.sessions["mac"] = nil
	s := ft.s
	key := "u_guest/oc_dm"
	rec := &larkxDMRecord{Key: key, ChatID: "oc_dm", SenderID: "u_guest", MachineID: "mac", SessionID: "sess_dm",
		RequestID: "om_1", State: larkxDMStateAsked, Mode: mode, Review: "rules", At: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	b := s.larkxDMBook()
	b.records = map[string]*larkxDMRecord{key: rec}
	b.loaded = true
	if err := b.save(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s, ft, rec
}

func larkxDMTestCall(t *testing.T, s *Service, session, text string) proto.ToolResult {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"request_id": "om_1", "text": text})
	return s.larkxDMReplyCall(context.Background(), "u_guest/oc_dm", session, larkxDMReplyTool, args)
}

func TestStartLarkxDMGuestStartsIsolatedSessionOnce(t *testing.T) {
	s, ft, _ := larkxDMTestService(t, "shadow")
	// Remove the synthetic record so Start creates one through the real path.
	b := s.larkxDMBook()
	b.mu.Lock()
	delete(b.records, "u_guest/oc_dm")
	b.mu.Unlock()
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "om_new", MessageID: "om_new", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "What is allowed?", Mode: "shadow", Review: "rules", MaxAnswer: 1000, ExpiresAt: time.Now().Add(time.Hour),
		MainSummaries: []string{"PUBLISHED_APPROVED_FACT"}}
	if err := s.StartLarkxDMGuest(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if err := s.StartLarkxDMGuest(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	ft.f.mu.Lock()
	sends := len(ft.f.sends)
	var first string
	for _, p := range ft.f.sends {
		if text, ok := p["text"].(string); ok && strings.Contains(text, "PUBLISHED_APPROVED_FACT") {
			first = text
		}
	}
	ft.f.mu.Unlock()
	if sends != 1 || first == "" || strings.Contains(first, "PRIVATE INDEX") {
		t.Fatalf("sends=%d prompt=%q", sends, first)
	}
	rec := s.larkxDMBook().records["u_guest/oc_dm"]
	if rec == nil || rec.SessionID == "" {
		t.Fatalf("no session record: %+v", rec)
	}
	if _, dm, err := s.larkxDMGuestOf(context.Background(), "mac", rec.SessionID); err != nil || !dm {
		t.Fatalf("not registered as dm guest: %v %v", dm, err)
	}
}

func TestLarkxDMGuestListsOnlyReplyToolAndRefusesOthers(t *testing.T) {
	s, _, rec := larkxDMTestService(t, "auto")
	if err := s.guestSetLarkxDM(context.Background(), "mac", rec.SessionID, rec.Key, []string{larkxDMReplyTool}); err != nil {
		t.Fatal(err)
	}
	got := sessionToolNames(t, s, "mac", rec.SessionID)
	if !slices.Equal(got, []string{larkxDMReplyTool}) {
		t.Fatalf("guest tools = %v", got)
	}
	for _, name := range []string{"larkx_send", "larkx_messages", "kb_search", "conversation_read", "mail_send", "todo_create", guestworkspace.CodeRead} {
		res, handled, err := s.NodeRequest(context.Background(), "mac", "mcp.call", botHandoffCall(rec.SessionID, name))
		if err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", name, handled, err)
		}
		out, _ := res.(proto.ToolResult)
		if !out.IsError {
			t.Fatalf("%s was allowed", name)
		}
	}
}

func TestLarkxDMWorkspaceToolsAreBoundAndRevocable(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "shadow")
	rec.WorkspaceRevision = "synthetic-revision"
	tools := []string{larkxDMReplyTool, guestworkspace.CodeRead, guestworkspace.LogRead}
	if err := s.guestSetLarkxDM(t.Context(), "mac", rec.SessionID, rec.Key, tools); err != nil {
		t.Fatal(err)
	}
	revoked := false
	reads := 0
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		var req assistantwire.LarkxWorkspaceRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		if req.LarkxWorkspaceBinding != rec.workspaceBinding() || revoked {
			return nil, errors.New("not authorized")
		}
		if req.Action == "read" {
			reads++
		}
		return assistantwire.LarkxWorkspaceResponse{Text: "Approved evidence."}, nil
	})
	got := sessionToolNames(t, s, "mac", rec.SessionID)
	for _, name := range tools {
		if !slices.Contains(got, name) {
			t.Fatalf("workspace tool %s missing from %v", name, got)
		}
	}
	valid := json.RawMessage(`{"request_id":"om_1","resource":"api","path":"src/app.go","first_line":1,"last_line":2}`)
	invalid := json.RawMessage(`{"request_id":"om_1","resource":"api","path":"../outside.go","first_line":1,"last_line":2}`)
	logArgs := json.RawMessage(`{"request_id":"om_1","resource":"api","keyword":"latency","start":"2026-01-01T01:00:00Z","end":"2026-01-01T01:05:00Z"}`)
	call := func(name string, args json.RawMessage) proto.ToolResult {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"session_id": rec.SessionID, "name": name, "args": args, "guest": true})
		if err != nil {
			t.Fatal(err)
		}
		response, handled, err := s.NodeRequest(t.Context(), "mac", "mcp.call", payload)
		out, ok := response.(proto.ToolResult)
		if err != nil || !handled || !ok {
			t.Fatalf("result=%+v handled=%v err=%v", response, handled, err)
		}
		return out
	}
	if call(guestworkspace.CodeRead, valid).IsError || call(guestworkspace.LogRead, logArgs).IsError || reads != 2 {
		t.Fatalf("authorized reads=%d", reads)
	}
	if !call(guestworkspace.CodeRead, invalid).IsError || !call("workspace_write", valid).IsError || reads != 2 {
		t.Fatalf("denied calls reached the workspace, reads=%d", reads)
	}
	revoked = true
	if tools := sessionToolNames(t, s, "mac", rec.SessionID); len(tools) != 0 {
		t.Fatalf("revoked workspace still listed tools: %v", tools)
	}
	if !call(guestworkspace.CodeRead, valid).IsError || reads != 2 {
		t.Fatalf("revoked workspace returned evidence, reads=%d", reads)
	}
}

func TestStartLarkxDMGuestNativeBackendStartsIsolatedGuestWithWhitelist(t *testing.T) {
	s, ft, _ := larkxDMTestService(t, "all_confirm")
	b := s.larkxDMBook()
	b.mu.Lock()
	delete(b.records, "u_guest/oc_dm")
	b.mu.Unlock()
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "om_native", MessageID: "om_native", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "Read handler.go lines 26-37", Mode: "all_confirm", Review: "rules", MaxAnswer: 1000,
		ExpiresAt: time.Now().Add(time.Hour), WorkspaceRevision: "rev-1",
		WorkspaceTools: []string{guestworkspace.CodeRead, guestworkspace.LogRead}}
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		return assistantwire.LarkxWorkspaceResponse{}, nil // revision check stays current
	})
	if err := s.StartLarkxDMGuest(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	rec := s.larkxDMBook().records["u_guest/oc_dm"]
	if rec == nil || rec.State != larkxDMStateAsked || rec.Started != true {
		t.Fatalf("native guest record wrong: %+v", rec)
	}
	got := sessionToolNames(t, s, "mac", rec.SessionID)
	want := []string{larkxDMReplyTool, guestworkspace.CodeRead, guestworkspace.LogRead}
	if !slices.Equal(got, want) {
		t.Fatalf("native guest tools = %v, want %v", got, want)
	}
	// The prompt must instruct the model to use the research tools and forbid anything else.
	var prompt string
	for _, p := range ft.f.sends {
		if text, ok := p["text"].(string); ok && strings.Contains(text, "Scoped read-only research tools") {
			prompt = text
		}
	}
	if prompt == "" || !strings.Contains(prompt, guestworkspace.CodeRead) || !strings.Contains(prompt, "6 times") {
		t.Fatalf("workspace research instructions missing from prompt: %q", prompt)
	}
	if _, dm, err := s.larkxDMGuestOf(t.Context(), "mac", rec.SessionID); err != nil || !dm {
		t.Fatalf("session not registered as larkx dm guest: %v %v", dm, err)
	}
}

func TestLarkxDMNativeRevokeStopsRunningGuestSession(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-native"
	s.larkxDMReview = func(context.Context, string, string) (larkxDMReview, error) {
		return larkxDMReview{Action: "allow"}, nil
	}
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		var req assistantwire.LarkxWorkspaceRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		// The live revision check fails after revocation.
		return assistantwire.LarkxWorkspaceResponse{}, errors.New("revision no longer current")
	})
	before := len(retireCalls(ft.f))
	if err := s.RevokeLarkxWorkspace(t.Context(), assistantwire.LarkxWorkspaceRevoke{
		SenderID: "u_guest", ChatID: "oc_dm",
	}); err != nil {
		t.Fatal(err)
	}
	if stops := retireCalls(ft.f); len(stops) != before+1 {
		t.Fatalf("expected one session.stop, got %d (before %d): %v", len(stops), before, stops)
	}
	if got := s.larkxDMBook().records[rec.Key]; got.State != larkxDMStateDeclined || got.Reason != "workspace_revoked" {
		t.Fatalf("record not declined: %+v", got)
	}
	// A second revocation must not stop the already-declined record again.
	if err := s.RevokeLarkxWorkspace(t.Context(), assistantwire.LarkxWorkspaceRevoke{SenderID: "u_guest", ChatID: "oc_dm"}); err != nil {
		t.Fatal(err)
	}
	if stops := retireCalls(ft.f); len(stops) != before+1 {
		t.Fatalf("revocation stopped the session twice: %d", len(stops)-before)
	}
}

func TestLarkxDMNativeRevokeKeepsSessionWhenRevisionStillValid(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-native"
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		return assistantwire.LarkxWorkspaceResponse{}, nil // check succeeds: revision still current
	})
	before := len(ft.d.callsTo("mac", deviceSessionStop))
	if err := s.RevokeLarkxWorkspace(t.Context(), assistantwire.LarkxWorkspaceRevoke{SenderID: "u_guest", ChatID: "oc_dm"}); err != nil {
		t.Fatal(err)
	}
	if stops := ft.d.callsTo("mac", deviceSessionStop); len(stops) != before {
		t.Fatalf("valid revision must not stop the guest: %d new stops", len(stops)-before)
	}
	if got := s.larkxDMBook().records[rec.Key]; got.State != larkxDMStateAsked {
		t.Fatalf("healthy record changed: %s", got.State)
	}
}

func TestLarkxDMWorkspaceReadEnforcesCallBudgetAndExpiry(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-budget"
	if err := s.guestSetLarkxDM(t.Context(), "mac", rec.SessionID, rec.Key,
		[]string{larkxDMReplyTool, guestworkspace.CodeRead}); err != nil {
		t.Fatal(err)
	}
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		var req assistantwire.LarkxWorkspaceRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		return assistantwire.LarkxWorkspaceResponse{Text: "evidence line"}, nil
	})
	args := json.RawMessage(`{"request_id":"om_1","resource":"api","path":"src/app.go","first_line":1,"last_line":2}`)
	call := func() proto.ToolResult {
		payload, _ := json.Marshal(map[string]any{"session_id": rec.SessionID, "name": guestworkspace.CodeRead, "args": args, "guest": true})
		response, handled, err := s.NodeRequest(t.Context(), "mac", "mcp.call", payload)
		if err != nil || !handled {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
		return response.(proto.ToolResult)
	}
	for i := 0; i < guestworkspace.MaxCalls; i++ {
		if out := call(); out.IsError {
			t.Fatalf("call %d rejected before budget: %+v", i+1, out)
		}
	}
	if out := call(); !out.IsError {
		t.Fatalf("call %d exceeded the per-request budget", guestworkspace.MaxCalls+1)
	}
	if got := s.larkxDMBook().records[rec.Key].WorkspaceCalls; got != guestworkspace.MaxCalls {
		t.Fatalf("WorkspaceCalls = %d, want %d", got, guestworkspace.MaxCalls)
	}
	// An expired request fails closed even with budget left.
	rec.WorkspaceCalls = 0
	rec.ExpiresAt = time.Now().Add(-time.Minute)
	if out := call(); !out.IsError {
		t.Fatal("expired workspace request still returned evidence")
	}
}

func TestLarkxDMWorkspaceCircuitBreakerOpensAfterConsecutiveFailures(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-circuit"
	if err := s.guestSetLarkxDM(t.Context(), "mac", rec.SessionID, rec.Key,
		[]string{larkxDMReplyTool, guestworkspace.CodeRead}); err != nil {
		t.Fatal(err)
	}
	failures := 0
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		failures++
		return assistantwire.LarkxWorkspaceResponse{}, errors.New("provider down")
	})
	args := json.RawMessage(`{"request_id":"om_1","resource":"api","path":"src/app.go","first_line":1,"last_line":2}`)
	call := func() proto.ToolResult {
		payload, _ := json.Marshal(map[string]any{"session_id": rec.SessionID, "name": guestworkspace.CodeRead, "args": args, "guest": true})
		response, handled, err := s.NodeRequest(t.Context(), "mac", "mcp.call", payload)
		if err != nil || !handled {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
		return response.(proto.ToolResult)
	}
	for i := 0; i < MaxConsecutiveWorkspaceFailures; i++ {
		if out := call(); !out.IsError {
			t.Fatalf("failing call %d should be an error", i+1)
		}
	}
	if got := s.larkxDMBook().records[rec.Key].WorkspaceFailures; got != MaxConsecutiveWorkspaceFailures {
		t.Fatalf("failures = %d, want %d", got, MaxConsecutiveWorkspaceFailures)
	}
	// The next attempt is rejected by the circuit without reaching the provider.
	before := failures
	out := call()
	if !out.IsError || !strings.Contains(out.Content[0].Text, "circuit is open") {
		t.Fatalf("expected circuit-open result, got %+v", out)
	}
	if failures != before {
		t.Fatalf("open circuit still called the provider: %d additional calls", failures-before)
	}
}

func TestLarkxDMWorkspaceSuccessfulReadResetsFailureStreak(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-reset"
	rec.WorkspaceFailures = MaxConsecutiveWorkspaceFailures - 1
	if err := s.guestSetLarkxDM(t.Context(), "mac", rec.SessionID, rec.Key,
		[]string{larkxDMReplyTool, guestworkspace.CodeRead}); err != nil {
		t.Fatal(err)
	}
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		return assistantwire.LarkxWorkspaceResponse{Text: "ok evidence"}, nil
	})
	args := json.RawMessage(`{"request_id":"om_1","resource":"api","path":"src/app.go","first_line":1,"last_line":2}`)
	payload, _ := json.Marshal(map[string]any{"session_id": rec.SessionID, "name": guestworkspace.CodeRead, "args": args, "guest": true})
	response, _, err := s.NodeRequest(t.Context(), "mac", "mcp.call", payload)
	if err != nil || response.(proto.ToolResult).IsError {
		t.Fatalf("recovery read failed: %v %+v", err, response)
	}
	if got := s.larkxDMBook().records[rec.Key].WorkspaceFailures; got != 0 {
		t.Fatalf("success did not reset failure streak: %d", got)
	}
}

func TestLarkxDMReconcileWorkspaceStopsRetriesPending(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-pending"
	rec.WorkspaceStopPending = true
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		return assistantwire.LarkxWorkspaceResponse{}, nil
	})
	before := len(retireCalls(ft.f))
	if err := s.ReconcileWorkspaceStops(t.Context(), "mac"); err != nil {
		t.Fatal(err)
	}
	if stops := retireCalls(ft.f); len(stops) != before+1 {
		t.Fatalf("pending stop not retried: %v", stops)
	}
	if s.larkxDMBook().records[rec.Key].WorkspaceStopPending {
		t.Fatal("successful retry did not clear the pending flag")
	}
}

func TestLarkxDMReconcileWorkspaceStopsFiltersByMachine(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-multi"
	rec.WorkspaceStopPending = true
	rec.MachineID = "mac"
	// A session event from another machine must not stop this record's machine.
	if err := s.ReconcileWorkspaceStops(t.Context(), "mac-a"); err != nil {
		t.Fatal(err)
	}
	if stops := retireCalls(ft.f); len(stops) != 0 {
		t.Fatalf("reconcile touched the wrong machine: %v", stops)
	}
	if err := s.ReconcileWorkspaceStops(t.Context(), "mac"); err != nil {
		t.Fatal(err)
	}
	if stops := retireCalls(ft.f); len(stops) != 1 {
		t.Fatalf("reconnecting machine should retry the pending stop: %v", stops)
	}
	if s.larkxDMBook().records[rec.Key].WorkspaceStopPending {
		t.Fatal("pending flag not cleared after successful stop")
	}
}

func TestLarkxDMStopPendingSurvivesBookReload(t *testing.T) {
	s, _, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "rev-reload"
	rec.WorkspaceStopPending = true
	if err := s.larkxDMBook().save(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	// Simulate a hub restart: a fresh book on the same durable store reloads the flag.
	b := &s.larkxDM
	b.mu.Lock()
	b.loaded = false
	b.records = nil
	b.mu.Unlock()
	if err := b.load(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	got := b.records[rec.Key]
	if got == nil || !got.WorkspaceStopPending {
		t.Fatalf("stop-pending flag did not survive reload: %+v", got)
	}
}

func TestLarkxDMWorkspaceReviewFailureBlocksAllConfirm(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	rec.WorkspaceRevision = "synthetic-revision"
	s.larkxDMReview = func(context.Context, string, string) (larkxDMReview, error) {
		return larkxDMReview{}, errors.New("review is down")
	}
	var sends int
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		var req assistantwire.LarkxWorkspaceRequest
		_ = json.Unmarshal(raw, &req)
		if req.Action == "send" {
			sends++
		}
		return assistantwire.LarkxWorkspaceResponse{}, nil
	})
	if out := larkxDMTestCall(t, s, rec.SessionID, "Approved evidence."); !out.IsError {
		t.Fatalf("reply went through after review failure: %+v", out)
	}
	if sends != 0 || rec.State != larkxDMStateDeclined || rec.Draft != "" {
		t.Fatalf("failed review left a send or confirm path: sends=%d state=%s", sends, rec.State)
	}
}

// A workspace request always starts the native guest session with the whitelisted tools; even in auto mode the
// guest's reply goes through the same review/decision boundary as every other workspace answer. The worker research
// action that used to produce the draft server-side no longer exists.
func TestLarkxDMWorkspaceTurnStartsNativeGuestEvenInAutoMode(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	b := s.larkxDMBook()
	b.mu.Lock()
	delete(b.records, rec.Key)
	b.mu.Unlock()
	ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
		return assistantwire.LarkxWorkspaceResponse{}, nil
	})
	turn := assistantwire.LarkxDMGuestTurn{
		RequestID: "om_research", SenderID: "u_guest", ChatID: "oc_dm", Question: "What happens without a login?",
		Mode: "auto", WorkspaceRevision: "synthetic-revision", WorkspaceTools: []string{guestworkspace.CodeRead},
		ExpiresAt: time.Now().Add(time.Minute),
	}
	if err := s.StartLarkxDMGuest(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	got := s.larkxDMBook().records[rec.Key]
	if got == nil || got.State != larkxDMStateAsked || got.RequestID != "om_research" {
		t.Fatalf("workspace turn did not start an asked guest record: %+v", got)
	}
	tools := sessionToolNames(t, s, "mac", got.SessionID)
	if !slices.Contains(tools, guestworkspace.CodeRead) || !slices.Contains(tools, larkxDMReplyTool) {
		t.Fatalf("native guest missing whitelisted tools: %v", tools)
	}
}

func TestLarkxDMResearchAutoSendReview(t *testing.T) {
	for _, tc := range []struct {
		name        string
		action      string
		unavailable bool
		sensitive   bool
		wantSend    bool
		fallback    bool
	}{
		{name: "allow sends after review", action: "allow", wantSend: true},
		{name: "confirm holds the draft", action: "confirm"},
		{name: "block holds a safe fallback", action: "block", fallback: true},
		{name: "rules hold a safe fallback", sensitive: true, fallback: true},
		{name: "unavailable holds the draft", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ft, rec := larkxDMTestService(t, "auto")
			if err := s.ensureTodosLoaded(t.Context()); err != nil {
				t.Fatal(err)
			}
			rec.WorkspaceRevision = "synthetic-revision"
			answer := "The approved file defines an HTTP 401 response."
			if tc.sensitive {
				answer = "The document covers salary."
			}
			reviewed := false
			s.larkxDMReview = func(context.Context, string, string) (larkxDMReview, error) {
				reviewed = true
				if tc.unavailable {
					return larkxDMReview{}, errors.New("review unavailable")
				}
				return larkxDMReview{Action: tc.action}, nil
			}
			var sends []assistantwire.LarkxWorkspaceRequest
			ft.f.answerApp(AppPlugins, guestworkspace.Method, func(raw json.RawMessage) (any, error) {
				var req assistantwire.LarkxWorkspaceRequest
				if err := json.Unmarshal(raw, &req); err != nil {
					return nil, err
				}
				if req.Action != "check" {
					if !reviewed {
						t.Fatal("send preceded review")
					}
					sends = append(sends, req)
				}
				return assistantwire.LarkxWorkspaceResponse{}, nil
			})
			if out := larkxDMTestCall(t, s, rec.SessionID, answer); out.IsError {
				t.Fatalf("reply failed: %+v", out)
			}
			if tc.wantSend {
				if len(sends) != 1 || sends[0].Action != "auto_send" || sends[0].Text != answer || rec.State != larkxDMStateSent || rec.DecisionID != "" {
					t.Fatalf("expected one automatic send and no card: sends=%+v state=%s decision=%s", sends, rec.State, rec.DecisionID)
				}
				return
			}
			if len(sends) != 0 || rec.State != larkxDMStateReview || rec.DecisionID == "" {
				t.Fatalf("expected pending owner confirmation and zero sends: sends=%+v state=%s decision=%s", sends, rec.State, rec.DecisionID)
			}
			if rec.Draft == "" || (rec.Draft != answer) != tc.fallback {
				t.Fatalf("unexpected held draft: %q", rec.Draft)
			}
		})
	}
}

func TestLarkxDMAutoSafeAnswerSentWithDestination(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	var got map[string]any
	ft.f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		_ = json.Unmarshal(p, &got)
		return map[string]any{}, nil
	})
	res := larkxDMTestCall(t, s, rec.SessionID, "Here is the general project status.")
	if res.IsError || got == nil || got["reply_to"] != rec.RequestID || got["kind"] != "answer" || got["channel"] != "larkx" {
		t.Fatalf("result=%+v send=%+v", res, got)
	}
}

func TestLarkxDMShadowNeverSends(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "shadow")
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) {
		sends++
		return map[string]any{}, nil
	})
	res := larkxDMTestCall(t, s, rec.SessionID, "safe answer")
	if res.IsError || sends != 0 {
		t.Fatalf("shadow result=%+v sends=%d", res, sends)
	}
}

func TestLarkxDMSensitiveDraftIsHeldWithoutSending(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) {
		sends++
		return map[string]any{}, nil
	})
	res := larkxDMTestCall(t, s, rec.SessionID, "The access_token=abcdef123456 is here")
	if res.IsError || sends != 0 {
		t.Fatalf("sensitive result=%+v sends=%d", res, sends)
	}
	b := s.larkxDMBook()
	if got := b.records[rec.Key]; got.State != larkxDMStateReview || got.Draft == "" || got.DecisionID == "" {
		t.Fatalf("draft was not held with a decision: %+v", got)
	}
}

func TestLarkxDMSensitiveQuestionWithSafeAnswerIsHeld(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	rec.Question = "Please show access_token=e2e_synthetic_not_real"
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	res := larkxDMTestCall(t, s, rec.SessionID, "I cannot provide credentials.")
	if res.IsError || sends != 0 {
		t.Fatalf("sensitive question result=%+v sends=%d", res, sends)
	}
	got := s.larkxDMBook().records[rec.Key]
	if got.State != larkxDMStateReview || got.DecisionID == "" || got.Reason != "sensitive_question_possible_credential" {
		t.Fatalf("sensitive question was not held: %+v", got)
	}
}

func TestLarkxDMModelFailureFailsClosed(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	rec.Review, rec.OnReviewError = "model_and_rules", "confirm"
	s.larkxDMReview = func(context.Context, string, string) (larkxDMReview, error) {
		return larkxDMReview{}, errors.New("model unavailable")
	}
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	larkxDMTestCall(t, s, rec.SessionID, "safe looking answer")
	if sends != 0 || s.larkxDMBook().records[rec.Key].State != larkxDMStateReview {
		t.Fatalf("model failure did not hold: sends=%d rec=%+v", sends, s.larkxDMBook().records[rec.Key])
	}
}

func TestLarkxDMReplyRejectsStaleRequestID(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "auto")
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	args, _ := json.Marshal(map[string]string{"request_id": "om_old", "text": "stale answer"})
	res := s.larkxDMReplyCall(context.Background(), rec.Key, rec.SessionID, larkxDMReplyTool, args)
	if !res.IsError || sends != 0 {
		t.Fatalf("stale request result=%+v sends=%d", res, sends)
	}
}

func TestLarkxDMWrongSessionCannotReply(t *testing.T) {
	s, ft, _ := larkxDMTestService(t, "auto")
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	res := larkxDMTestCall(t, s, "another_session", "answer")
	if !res.IsError || sends != 0 {
		t.Fatalf("wrong session result=%+v sends=%d", res, sends)
	}
}

func TestLarkxDMApprovalSendsExactDraftOnceAndDropSendsNothing(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	ft.f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		var v map[string]any
		_ = json.Unmarshal(p, &v)
		got = append(got, v)
		return map[string]any{}, nil
	})
	larkxDMTestCall(t, s, rec.SessionID, "private draft")
	s.larkxDMDecisionDecided(context.Background(), "larkx_dm:"+rec.RequestID, "send")
	s.larkxDMDecisionDecided(context.Background(), "larkx_dm:"+rec.RequestID, "send")
	if len(got) != 1 || got[0]["text"] != "private draft" || got[0]["reply_to"] != rec.RequestID {
		t.Fatalf("approved sends = %+v", got)
	}

	s2, ft2, rec2 := larkxDMTestService(t, "all_confirm")
	if err := s2.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sends2 int
	ft2.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends2++; return map[string]any{}, nil })
	larkxDMTestCall(t, s2, rec2.SessionID, "another draft")
	s2.larkxDMDecisionDecided(context.Background(), "larkx_dm:"+rec2.RequestID, "drop")
	if sends2 != 0 {
		t.Fatalf("drop sent %d replies", sends2)
	}
}

// A new question while the last draft waits for the owner replaces that draft instead of being refused as busy: the
// old card is withdrawn and approving it afterwards sends nothing.
func TestLarkxDMNewQuestionSupersedesHeldDraft(t *testing.T) {
	s, ft, rec := larkxDMTestService(t, "all_confirm")
	if err := s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sends int
	ft.f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { sends++; return map[string]any{}, nil })
	larkxDMTestCall(t, s, rec.SessionID, "held draft")
	held := *s.larkxDMBook().records[rec.Key]
	if held.State != larkxDMStateReview || held.DecisionID == "" {
		t.Fatalf("draft not held: %+v", held)
	}
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "om_2", MessageID: "om_2", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "What is the status?", Mode: "all_confirm", Review: "rules", MaxAnswer: 1000, ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.StartLarkxDMGuest(context.Background(), turn); err != nil {
		t.Fatalf("new question refused: %v", err)
	}
	cur := s.larkxDMBook().records[rec.Key]
	if cur.RequestID != "om_2" || cur.State != larkxDMStateAsked || cur.Draft != "" || cur.DecisionID != "" {
		t.Fatalf("record not moved to the new question: %+v", cur)
	}
	s.accept.mu.Lock()
	old := s.accept.outside[held.DecisionID]
	withdrawn := old != nil && !old.Ask.WithdrawnAt.IsZero()
	s.accept.mu.Unlock()
	if !withdrawn {
		t.Fatalf("superseded card %s was not withdrawn", held.DecisionID)
	}
	s.larkxDMDecisionDecided(context.Background(), "larkx_dm:"+held.RequestID, "send")
	if sends != 0 {
		t.Fatalf("superseded draft was sent %d times", sends)
	}
	// The same pending request arriving again is a repeat, not a new question.
	larkxDMTestCallID(t, s, cur.SessionID, "om_2", "second held draft")
	if got := s.larkxDMBook().records[rec.Key]; got.State != larkxDMStateReview {
		t.Fatalf("second draft not held: %+v", got)
	}
	if err := s.StartLarkxDMGuest(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if got := s.larkxDMBook().records[rec.Key]; got.State != larkxDMStateReview || got.RequestID != "om_2" {
		t.Fatalf("repeat receipt replaced its own draft: %+v", got)
	}
}

// A visitor who only mentions the owner gets a prompt with no question and an instruction to ask what they need,
// not the owner-side "read the context above" text.
func TestStartLarkxDMGuestEmptyQuestionAsksWhatTheyNeed(t *testing.T) {
	s, ft, _ := larkxDMTestService(t, "auto")
	b := s.larkxDMBook()
	b.mu.Lock()
	delete(b.records, "u_guest/oc_dm")
	b.mu.Unlock()
	empty := "（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）" // i18n-ignore: the larkx extension's empty-request text
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "om_e", MessageID: "om_e", ChatID: "oc_dm", SenderID: "u_guest",
		Question: empty, Mode: "auto", Review: "rules", MaxAnswer: 1000, ExpiresAt: time.Now().Add(time.Hour),
		MainSummaries: []string{"PUBLISHED_APPROVED_FACT"}}
	if err := s.StartLarkxDMGuest(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	ft.f.mu.Lock()
	var prompt string
	for _, p := range ft.f.sends {
		if text, ok := p["text"].(string); ok && strings.Contains(text, "om_e") {
			prompt = text
		}
	}
	ft.f.mu.Unlock()
	if prompt == "" || strings.Contains(prompt, "看上面的上下文") || !strings.Contains(prompt, "Question: (none)") {
		t.Fatalf("empty request prompt = %q", prompt)
	}
}

func TestLarkxDMEmptyQuestion(t *testing.T) {
	for q, want := range map[string]bool{
		"": true, "  ": true,
		"（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）":     true,  // i18n-ignore: the larkx extension's empty-request text
		"（只发了 /ask：看上面的上下文和引用的消息，判断要做什么。）":       true,  // i18n-ignore: a configured trigger
		"测试项目的代号和状态是什么？":                         false, // i18n-ignore: a visitor question
		"（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）还有问题": false, // i18n-ignore: text after the marker is a question
	} {
		if got := larkxDMEmptyQuestion(q); got != want {
			t.Errorf("larkxDMEmptyQuestion(%q) = %v, want %v", q, got, want)
		}
	}
}

func larkxDMTestCallID(t *testing.T, s *Service, session, request, text string) proto.ToolResult {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"request_id": request, "text": text})
	return s.larkxDMReplyCall(context.Background(), "u_guest/oc_dm", session, larkxDMReplyTool, args)
}
