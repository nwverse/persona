package t3code

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func t3codeIdleThread(id, title string) map[string]any {
	return map[string]any{
		"threadId":               id,
		"projectId":              "proj-1",
		"title":                  title,
		"status":                 "completed",
		"providerInstanceId":     "codex",
		"model":                  "gpt-5",
		"runtimeMode":            "approval-required",
		"interactionMode":        "default",
		"itemCount":              1,
		"updatedAt":              "2026-11-20T10:00:00.000Z",
		"pendingBackgroundTasks": []any{},
	}
}

func waitRefreshCycle(t *testing.T, f *fakeT3Code, h *bridgeHost) {
	t.Helper()
	// Two wake cycles guarantee that at least one full refresh() (including map swap and
	// runtime.sessions notification) completed strictly after the caller's state change.
	f.mu.Lock()
	calls := f.listCalls
	f.mu.Unlock()
	h.bridge.wakeSoon()
	waitFor(t, "first refresh after wake", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= calls+1
	})
	h.bridge.wakeSoon()
	waitFor(t, "second refresh after wake", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= calls+2
	})
}

func checkBridgeIdle(t *testing.T, h *bridgeHost) bool {
	t.Helper()
	raw, err := h.call(t, "runtime.check_idle", map[string]any{})
	if err != nil {
		t.Fatalf("runtime.check_idle: %v", err)
	}
	var out struct {
		Idle bool `json:"idle"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode runtime.check_idle: %v", err)
	}
	return out.Idle
}

// A thread started directly with a prompt must survive stale refreshes (or T3 Code projection lag)
// until t3_thread_list actually includes it, remain routable for follow-up RPCs, and prevent
// runtime.check_idle from falsely reporting idle while it is unlisted. Once listed and later
// archived/deleted, it must be dropped normally without being resurrected.
func TestT3CodeStartedThreadSurvivesStaleRefreshAndCheckIdle(t *testing.T) {
	swap(t, &PollInterval, time.Hour)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.startID = "thr-started"
	h := startBridgeHost(t, f, nil)
	waitFor(t, "initial thread listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle before starting a new thread")
	}

	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Hello T3"})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &started); err != nil {
		t.Fatalf("decode session.start: %v", err)
	}
	sid := started.Session.SessionID
	if sid != "t3code-thr-started" {
		t.Fatalf("started session_id = %q, want t3code-thr-started", sid)
	}

	// Simulate an in-flight stale refresh or projection lag where t3_thread_list still omits thr-started.
	waitRefreshCycle(t, f, h)

	if row := h.sessions()[sid]; row.SessionID != sid || row.Title != "Hello T3" {
		t.Fatalf("started session dropped by stale refresh: got %+v", row)
	}
	if _, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "follow up"}); err != nil {
		t.Fatalf("session.send after stale refresh failed: %v", err)
	}
	f.mu.Lock()
	sends := append([]string(nil), f.sends...)
	f.mu.Unlock()
	if len(sends) != 1 || sends[0] != "thr-started follow up" {
		t.Fatalf("sends = %q, want [thr-started follow up]", sends)
	}
	if checkBridgeIdle(t, h) {
		t.Fatal("runtime.check_idle returned true while newly started thread is not yet listed")
	}

	// Once T3 Code lists the thread as completed, runtime.check_idle becomes true and the pending record retires.
	f.mu.Lock()
	f.threads = []map[string]any{
		t3codeIdleThread("thr-1", "Existing done thread"),
		t3codeIdleThread("thr-started", "Hello T3"),
	}
	f.mu.Unlock()
	waitRefreshCycle(t, f, h)

	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle once started thread is listed as completed")
	}

	// Removing it from t3_thread_list afterwards (archived/deleted) must drop the session cleanly.
	f.mu.Lock()
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.mu.Unlock()
	waitRefreshCycle(t, f, h)

	if row := h.sessions()[sid]; row.SessionID != "" {
		t.Fatalf("archived thread was resurrected after being listed: %+v", row)
	}
	if _, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "too late"}); err == nil {
		t.Fatal("expected session_gone after thread disappeared post-listing")
	} else if code, _ := refusalOf(t, err); code != "session_gone" {
		t.Fatalf("refusal code = %q, want session_gone", code)
	}
}

// Closing a directly started thread before t3_thread_list ever includes it must clear the pending
// record so subsequent refreshes do not keep advertising it and runtime.check_idle returns true.
func TestT3CodeStartedThreadCloseBeforeListed(t *testing.T) {
	swap(t, &PollInterval, time.Hour)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.startID = "thr-close-early"
	h := startBridgeHost(t, f, nil)
	waitFor(t, "initial thread listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Temp task"})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &started); err != nil {
		t.Fatalf("decode session.start: %v", err)
	}
	sid := started.Session.SessionID

	// Keep the thread unlisted through a refresh, then close it before it ever appears in t3_thread_list.
	waitRefreshCycle(t, f, h)
	if _, err := h.call(t, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close: %v", err)
	}

	waitRefreshCycle(t, f, h)
	if row := h.sessions()[sid]; row.SessionID != "" {
		t.Fatalf("closed unlisted started thread remained listed: %+v", row)
	}
	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle after closing unlisted started thread")
	}
}
