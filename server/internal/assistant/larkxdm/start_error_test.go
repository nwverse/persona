package larkxdm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

type loggingTestHost struct {
	*testHost
	logs []string
}

func (h *loggingTestHost) Logf(format string, args ...any) {
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

func TestStartFailureLogsAndPersistsErrorDetail(t *testing.T) {
	s, baseHost, _ := newTestService("auto")
	store := baseHost.store
	h := &loggingTestHost{testHost: baseHost}
	s.host = h
	delete(s.book.records, "u_guest/oc_dm")

	refusal := &rpc.Error{
		Code:    "bad_request",
		Message: "a visitor's conversations and Agents start only where they run under the session id the hub gives them; agy picks its own, so nothing was started",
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
	for _, want := range []string{"start failed", "om_fail_start", "mac", "full=true", "agy picks its own"} {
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
	if rec.State != "failed" || rec.Reason != "start_or_send_failed" {
		t.Fatalf("record state/reason = %q/%q, want failed/start_or_send_failed", rec.State, rec.Reason)
	}
	if rec.MachineID != "" {
		t.Fatalf("fresh failed start should unbind MachineID, got %q", rec.MachineID)
	}
	if !strings.Contains(rec.Error, "agy picks its own") {
		t.Fatalf("record Error = %q, want refusal detail", rec.Error)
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
