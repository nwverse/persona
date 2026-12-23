package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type loggingTestHost struct {
	*testHost
	logs []string
}

func (h *loggingTestHost) Logf(format string, args ...any) {
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

func TestBuiltinAgyDMVisitorStartAndAnswerBinding(t *testing.T) {
	ctx := context.Background()
	s, baseHost, _ := newTestService("auto")
	h := &stopHost{testHost: baseHost, stopped: &[]string{}}
	s.host = h
	ids := 0
	s.newID = func() string { ids++; return fmt.Sprintf("prebound-%d", ids) }

	runs := func(_ context.Context, _ string, launcher string) (string, string, bool) {
		switch launcher {
		case "agy":
			return "agy", "", false // verified built-in Antigravity companion
		case "ext-agy":
			return "agy", "", true // external agy runtime
		case "codex":
			return "codex", "", false
		default:
			return "claude", "", false
		}
	}
	nothing := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}

	// Built-in agy is allowed for a confirmed DM visitor assistant.send and binds both prebound and runtime IDs.
	p := map[string]any{"launcher": "agy", "text": "hello"}
	root, known, err := s.KeepStart(ctx, "prebound-1", "", "mac", assistantwire.DeviceAssistantSend, p, runs, nothing)
	if err != nil {
		t.Fatalf("KeepStart(builtin agy assistant.send) err = %v", err)
	}
	if root != "prebound-1" || p["new_session_id"] != "prebound-1" {
		t.Fatalf("KeepStart root=%q new_session_id=%v, want prebound-1", root, p["new_session_id"])
	}
	res, err := s.KeepAnswer(ctx, root, "mac", assistantwire.DeviceAssistantSend, p, json.RawMessage(`{"session_id":"agy-rt-1"}`), nil, known)
	if err != nil || string(res) != `{"session_id":"agy-rt-1"}` {
		t.Fatalf("KeepAnswer = (%s, %v), want agy-rt-1", res, err)
	}
	if got, err := s.VisitorKept(ctx, "agy-rt-1"); err != nil || got != "prebound-1" {
		t.Fatalf("VisitorKept(agy-rt-1) = (%q, %v), want prebound-1", got, err)
	}

	// VisitorOf resolves both the agy runtime session and a child Agent spawned from it to the visitor root.
	step := func(m, id string) (string, bool, [][2]string) {
		if id == "child-agent-1" {
			return "", false, [][2]string{{m, "agy-rt-1"}}
		}
		return "", false, nil
	}
	if got := VisitorOf(ctx, "mac", "agy-rt-1", step, s.VisitorKept); got != "prebound-1" {
		t.Fatalf("VisitorOf(agy-rt-1) = %q, want prebound-1", got)
	}
	if got := VisitorOf(ctx, "mac", "child-agent-1", step, s.VisitorKept); got != "prebound-1" {
		t.Fatalf("VisitorOf(child-agent-1) = %q, want prebound-1", got)
	}

	// Refusals: external agy, codex, built-in agy on session.start, and built-in agy under Unsure stay blocked.
	for name, tc := range map[string]struct {
		root, method, launcher string
	}{
		"external agy assistant.send": {"prebound-1", assistantwire.DeviceAssistantSend, "ext-agy"},
		"codex assistant.send":        {"prebound-1", assistantwire.DeviceAssistantSend, "codex"},
		"codex session.start":         {"prebound-1", "session.start", "codex"},
		"builtin agy session.start":   {"prebound-1", "session.start", "agy"},
		"builtin agy unsure":          {Unsure, assistantwire.DeviceAssistantSend, "agy"},
	} {
		req := map[string]any{"launcher": tc.launcher}
		if _, _, err := s.KeepStart(ctx, tc.root, "origin-1", "mac", tc.method, req, runs, nothing); err == nil {
			t.Errorf("%s: KeepStart unexpectedly succeeded", name)
		}
	}

	// FullSession DM record: ReplyCallBySession accepts both the prebound ID (turn-1 node mapping) and the runtime ID,
	// while a distinct child conversation under the same root cannot hijack the reply tool.
	turn := basePhase1Turn()
	turn.Mode = "auto"
	turn.Review = "rules"
	turn.FullSession = true
	turn.RequestID = "om_agy_1"
	k := key(string(turn.SenderID), string(turn.ChatID))
	delete(s.book.records, k)
	s.newID = func() string { return "prebound-1" }
	h.startReturnID = func(testStartCall) string { return "agy-rt-1" }

	if err := s.Start(ctx, turn); err != nil {
		t.Fatalf("Start(fullSession agy) err = %v", err)
	}
	if !s.HasFullSession(ctx, "agy-rt-1") {
		t.Fatal("HasFullSession(agy-rt-1) = false, want true")
	}

	// A child conversation under the same visitor root must not match ReplyCallBySession.
	if err := s.keepStart(ctx, "prebound-1", "child-conv-1"); err != nil {
		t.Fatalf("keepStart child: %v", err)
	}
	if res := s.ReplyCallBySession(ctx, "child-conv-1", ReplyTool, json.RawMessage(`{"request_id":"om_agy_1","text":"hijack"}`)); !res.IsError {
		t.Fatalf("child conversation unexpectedly allowed to call ReplyCallBySession: %+v", res)
	}

	// Prebound ID (turn-1 node MCP mapping) succeeds in delivering the reply.
	if res := s.ReplyCallBySession(ctx, "prebound-1", ReplyTool, json.RawMessage(`{"request_id":"om_agy_1","text":"safe answer"}`)); res.IsError {
		t.Fatalf("ReplyCallBySession(prebound-1) failed: %+v", res)
	}

	// Follow-up turn reuses agy-rt-1 via SendOnce and accepts replies from agy-rt-1 directly.
	turn.RequestID = "om_agy_2"
	turn.Question = "follow up?"
	if err := s.Start(ctx, turn); err != nil {
		t.Fatalf("follow-up Start err = %v", err)
	}
	if len(h.startReqs) != 1 {
		t.Fatalf("follow-up should reuse existing agy-rt-1 session, got %d starts", len(h.startReqs))
	}
	if res := s.ReplyCallBySession(ctx, "agy-rt-1", ReplyTool, json.RawMessage(`{"request_id":"om_agy_2","text":"second answer"}`)); res.IsError {
		t.Fatalf("ReplyCallBySession(agy-rt-1) failed: %+v", res)
	}
}

func TestFullSessionPreboundReplyWithoutVisitorStartsBook(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	s.newID = func() string { return "prebound-unrestricted-1" }
	h.startReturnID = func(testStartCall) string { return "agy-unrestricted-rt-1" }

	turn := basePhase1Turn()
	turn.Mode = "auto"
	turn.Review = "rules"
	turn.FullSession = true
	turn.RequestID = "om_unrestricted_1"
	k := key(string(turn.SenderID), string(turn.ChatID))
	delete(s.book.records, k)

	// Start full session without recording anything in assistant.larkx_dm_visitor_starts
	// (mirrors unrestricted full-session mode where Visitor=false / DMVisitor="" skips KeepStart).
	if err := s.Start(ctx, turn); err != nil {
		t.Fatalf("Start err = %v", err)
	}
	if got := s.keptRoot(ctx, "agy-unrestricted-rt-1"); got != "" {
		t.Fatalf("expected empty visitor_starts book, got %q", got)
	}
	rec := s.book.records[k]
	if rec == nil || rec.SessionID != "agy-unrestricted-rt-1" || rec.PreboundSessionID != "prebound-unrestricted-1" {
		t.Fatalf("record = %+v, want SessionID=agy-unrestricted-rt-1 PreboundSessionID=prebound-unrestricted-1", rec)
	}

	// Unrelated sessions and child sessions must still be rejected.
	for _, bad := range []string{"other-session", "agy-unrestricted-rt-1::child", "prebound-unrestricted-1::child"} {
		if res := s.ReplyCallBySession(ctx, bad, ReplyTool, json.RawMessage(`{"request_id":"om_unrestricted_1","text":"hijack"}`)); !res.IsError {
			t.Fatalf("ReplyCallBySession(%q) unexpectedly succeeded: %+v", bad, res)
		}
	}

	// Prebound ID (rewritten by node PreboundMCP.Resolve) succeeds on turn 1 even without visitor_starts.
	if res := s.ReplyCallBySession(ctx, "prebound-unrestricted-1", ReplyTool, json.RawMessage(`{"request_id":"om_unrestricted_1","text":"turn 1 answer"}`)); res.IsError {
		t.Fatalf("ReplyCallBySession(prebound) failed: %+v", res)
	}

	// Follow-up turn succeeds with the runtime session ID as well.
	turn.RequestID = "om_unrestricted_2"
	turn.Question = "second question?"
	if err := s.Start(ctx, turn); err != nil {
		t.Fatalf("follow-up Start err = %v", err)
	}
	if res := s.ReplyCallBySession(ctx, "agy-unrestricted-rt-1", ReplyTool, json.RawMessage(`{"request_id":"om_unrestricted_2","text":"turn 2 answer"}`)); res.IsError {
		t.Fatalf("ReplyCallBySession(runtime) failed: %+v", res)
	}
}

func TestStartFailureLogsAndPersistsErrorDetail(t *testing.T) {
	s, baseHost, _ := newTestService("auto")
	store := baseHost.store
	h := &loggingTestHost{testHost: baseHost}
	s.host = h

	refusal := &rpc.Error{
		Code:    "bad_request",
		Message: "a visitor's conversations and Agents start only where they run under the session id the hub gives them; codex picks its own, so nothing was started",
	}
	h.startErr = refusal

	turn := basePhase1Turn()
	turn.RequestID = "om_fail_start"
	turn.FullSession = true
	k := key(string(turn.SenderID), string(turn.ChatID))
	delete(s.book.records, k)

	err := s.Start(context.Background(), turn)
	if !errors.Is(err, refusal) {
		t.Fatalf("Start err = %v, want %v", err, refusal)
	}
	if len(h.logs) != 1 {
		t.Fatalf("logs = %v, want 1 entry", h.logs)
	}
	logLine := h.logs[0]
	for _, want := range []string{"start failed", "om_fail_start", "mac", "full=true", "codex picks its own"} {
		if !strings.Contains(logLine, want) {
			t.Fatalf("log line %q missing %q", logLine, want)
		}
	}

	var saved map[string]*record
	if ok, err := store.Setting(context.Background(), sessionsKey, &saved); err != nil || !ok {
		t.Fatalf("read saved records: ok=%v err=%v", ok, err)
	}
	rec := saved[k]
	if rec == nil {
		t.Fatal("missing saved record after start failure")
	}
	if rec.State != "failed" || rec.Reason != "start_or_send_failed" || rec.MachineID != "" || !strings.Contains(rec.Error, "codex picks its own") {
		t.Fatalf("failed start record = %+v", rec)
	}

	// Recovery on a subsequent turn clears the stored Error detail.
	h.startErr = nil
	turn.RequestID = "om_ok_start"
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatalf("recovery Start err = %v", err)
	}
	saved = nil
	if _, err := store.Setting(context.Background(), sessionsKey, &saved); err != nil {
		t.Fatalf("read recovered records: %v", err)
	}
	if got := saved[k]; got == nil || !got.Started || got.Error != "" {
		t.Fatalf("recovered record = %+v, want Started=true and empty Error", got)
	}

	// SendOnce failure on an active bound session logs and persists the send error while keeping MachineID bound.
	s.book.records[k].State = stateSent
	h.sendErr = errors.New("node session send timed out")
	turn.RequestID = "om_fail_send"
	if err := s.Start(context.Background(), turn); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("SendOnce failure err = %v, want timeout", err)
	}
	if len(h.logs) != 2 || !strings.Contains(h.logs[1], "send failed") || !strings.Contains(h.logs[1], "node session send timed out") {
		t.Fatalf("send failure log = %v", h.logs)
	}
	saved = nil
	if _, err := store.Setting(context.Background(), sessionsKey, &saved); err != nil {
		t.Fatalf("read send-failed records: %v", err)
	}
	if got := saved[k]; got == nil || got.State != "failed" || got.Reason != "start_or_send_failed" || got.MachineID != "mac" || !strings.Contains(got.Error, "node session send timed out") {
		t.Fatalf("send-failed record = %+v", got)
	}
}
