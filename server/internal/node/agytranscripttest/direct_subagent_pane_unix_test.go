//go:build linux

package agytranscripttest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

func writeAgySubagentTranscript(t *testing.T, agyDir, convID, body string) {
	t.Helper()
	p := filepath.Join(agyDir, "brain", convID, filepath.FromSlash(panebind.TranscriptPath))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func holdAgyPresenceLockReleasable(t *testing.T, agyDir, rawID string) func() {
	t.Helper()
	p := filepath.Join(agyDir, "presence", rawID+".lock")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = f.Close()
		}
	}
	t.Cleanup(release)
	return release
}

// End-to-end verification of nwverse/persona#53515 using a real Linux kernel LOCK_EX FLOCK on
// presence/<subagent>.lock:
//  1. A pane directly running a built-in Antigravity subagent with an active foreground FLOCK binds
//     to the subagent conversation, serves its transcript, stays visible as a top-level row (not an
//     Orca orphan subagent), and routes companion stop for the subagent to that pane.
//  2. Two-pane isolation: pane A running parent P with a stale report of S resolves to P without
//     flicker while pane B holding S's FLOCK resolves to S; Orca preamble workers (without
//     ParentSessionID) remain classified as Orca subagents.
//  3. Once S's FLOCK is released, a single pane reporting S resolves back to parent P (#32816).
func TestAgyDirectForegroundSubagentPaneBindIsolationAndOrcaRow(t *testing.T) {
	if _, err := os.ReadFile(panebind.DefaultProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}

	const (
		parentID     = "11111111-2222-4333-8444-555555555551"
		subID        = "aaaaaaaa-2222-4333-8444-555555555552"
		orcaWorkerID = "bbbbbbbb-2222-4333-8444-555555555553"
		paneA        = "w1:p1"
		paneB        = "w1:p2"
		paneC        = "w1:p3"
	)

	selfPID := os.Getpid()
	otherPID := selfPID + 100000

	m := &herdrMock{}
	dir, agyDir, call := newDesktopParityNode(t, m, true)

	writeAgySubagentTranscript(t, agyDir, parentID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T14:20:00Z","content":"Parent main prompt"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T14:20:01Z","content":"Parent reply text.","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"work"}}]}`+"\n"+
			fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-15T14:20:02Z","content":"conversationId=%s"}`+"\n", subID))
	writeAgySubagentTranscript(t, agyDir, subID,
		fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","created_at":"2026-12-15T14:20:03Z","content":"[Message] sender=%s"}`+"\n", parentID)+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T14:20:04Z","content":"Direct foreground subagent reply."}`+"\n")
	writeAgySubagentTranscript(t, agyDir, orcaWorkerID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T14:20:05Z","content":"You are working inside Orca, a multi-agent IDE. You are a dispatched worker."}`+"\n")

	releaseSubLock := holdAgyPresenceLockReleasable(t, agyDir, subID)

	hello := map[string]any{
		"runtime": "agy",
		"agent":   "agy",
		"name":    "Antigravity",
		"version": "test",
		"caps":    map[string]any{"send": true},
	}
	sessions := []any{
		map[string]any{"session_id": "agy-" + parentID, "agent": "agy", "cwd": dir, "status": "done", "title": "Parent"},
		map[string]any{"session_id": "agy-" + subID, "agent": "agy", "cwd": dir, "status": "working", "title": "Direct Subagent", "is_subagent": true, "parent_session_id": "agy-" + parentID},
		map[string]any{"session_id": "agy-" + orcaWorkerID, "agent": "agy", "cwd": dir, "status": "working", "title": "Orca Worker", "is_subagent": true},
	}
	dialFakeRuntime(t, filepath.Join(dir, "runtime.sock"), "fake-agy", hello, sessions, func(string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})

	paneAgent := func(paneID, convID string, fgPID int) map[string]any {
		return map[string]any{
			"agent":                   "agy",
			"agent_status":            proto.StatusWorking,
			"pane_id":                 paneID,
			"tab_id":                  "w1:t1",
			"workspace_id":            "w1",
			"cwd":                     dir,
			"foreground_pid":          fgPID,
			"terminal_title_stripped": "agy",
			"terminal_title":          "agy",
			"agent_session": map[string]any{
				"kind":   "id",
				"value":  convID,
				"source": "herdr:antigravity_cli",
				"agent":  "agy",
			},
		}
	}

	listByPane := func() map[string]proto.Session {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var res struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := call(ctx, "sessions.list", map[string]any{"refresh": true}, &res); err != nil {
			t.Fatalf("sessions.list: %v", err)
		}
		byPane := map[string]proto.Session{}
		for _, s := range res.Sessions {
			if s.PaneID != "" {
				byPane[s.PaneID] = s
			}
		}
		return byPane
	}

	itemsText := func(sessionID string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var res struct {
			Items []proto.Item `json:"items"`
		}
		if err := call(ctx, "session.items", map[string]any{"session_id": sessionID}, &res); err != nil {
			t.Fatalf("session.items(%s): %v", sessionID, err)
		}
		var sb strings.Builder
		for _, it := range res.Items {
			sb.WriteString(it.Text)
			sb.WriteByte('\n')
		}
		return sb.String()
	}

	// Phase 1: Two-pane isolation + Orca worker distinction.
	// - Pane A runs parent P with a stale report of S (does NOT own S's FLOCK).
	// - Pane B directly runs S (owns real kernel FLOCK on presence/<S>.lock via selfPID).
	// - Pane C runs Orca preamble worker (companion row has is_subagent=true, parent_session_id="").
	m.mu.Lock()
	m.agents = []map[string]any{
		paneAgent(paneA, subID, otherPID),
		paneAgent(paneB, subID, selfPID),
		paneAgent(paneC, orcaWorkerID, otherPID),
	}
	m.mu.Unlock()

	var rowA, rowB, rowC proto.Session
	pollUntil(t, 5*time.Second, "two-pane isolation and orca classification", func() bool {
		byPane := listByPane()
		var okA, okB, okC bool
		rowA, okA = byPane[paneA]
		rowB, okB = byPane[paneB]
		rowC, okC = byPane[paneC]
		return okA && okB && okC &&
			strings.Contains(itemsText(rowA.SessionID), "Parent reply text.") &&
			strings.Contains(itemsText(rowB.SessionID), "Direct foreground subagent reply.")
	})

	if rowA.IsSubagent || rowA.ParentSessionID != "" {
		t.Fatalf("pane A (parent) = (is_subagent=%v, parent=%q), want top-level parent row", rowA.IsSubagent, rowA.ParentSessionID)
	}
	if rowB.IsSubagent || rowB.ParentSessionID != "" {
		t.Fatalf("pane B (direct foreground subagent) marked as Orca orphan: is_subagent=%v parent=%q", rowB.IsSubagent, rowB.ParentSessionID)
	}
	if !rowC.IsSubagent || rowC.ParentSessionID != "" {
		t.Fatalf("pane C (Orca preamble worker) = (is_subagent=%v, parent=%q), want Orca orphan subagent", rowC.IsSubagent, rowC.ParentSessionID)
	}

	// Phase 2: Release S's FLOCK and leave only Pane A reporting S -> resolves back to parent P (#32816).
	releaseSubLock()
	m.mu.Lock()
	m.agents = []map[string]any{
		paneAgent(paneA, subID, selfPID),
	}
	m.mu.Unlock()
	pollUntil(t, 5*time.Second, "pane A background subagent resolves to parent P", func() bool {
		byPane := listByPane()
		r, ok := byPane[paneA]
		return ok && strings.Contains(itemsText(r.SessionID), "Parent reply text.")
	})
}
