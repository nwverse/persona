package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPaneInterruptReportsRefusedKey(t *testing.T) {
	for kind, row := range map[string]string{"agy": agyRow, "cursor": "cursor-w1-p1", "opencode": "opencode-w1-p1", "gemini": "gemini-w1-p1"} {
		t.Run(kind, func(t *testing.T) {
			n := startNode(t, nil)
			f := n.listenTerminal()
			f.mu.Lock()
			f.agentKind, f.agentStatus, f.anonymous = kind, proto.StatusWorking, true
			f.mu.Unlock()
			f.setError("pane.send_keys", "internal", "key refused")
			n.configure()
			n.untilRow("the running terminal", row, func(s proto.Session) bool { return s.PaneID == pane })
			res := n.ask("session.interrupt", row, nil)
			if !strings.Contains(res.message, "key refused") || len(f.typedMethods("pane.send_keys")) == 0 {
				t.Fatalf("answer %+v, keys %v", res, f.got())
			}
		})
	}
}

func TestStopOfAnUnlistedRuntimeSessionIsNotRunning(t *testing.T) {
	n := startNode(t, nil)
	f := n.listenTerminal()
	f.markGone()
	n.configure()
	// A connected companion has published its full list without this conversation.
	n.connect(plugin{id: "agy", caps: map[string]bool{"interrupt": true}}).list("agy-other")
	const unlisted = "agy-b-a489e5d4-d97e-4a1e-a56b-7e2262c8ddea"
	res := n.ask("session.stop", unlisted, nil)
	var stopped, retired map[string]any
	if res.code != "" || res.message != "" || json.Unmarshal([]byte(res.result), &stopped) != nil || stopped["stopped"] != false {
		t.Fatalf("stop = %+v, want not running", res)
	}
	res = n.ask("session.retire", unlisted, nil)
	if res.code != "" || res.message != "" || json.Unmarshal([]byte(res.result), &retired) != nil || retired["closed"] != false {
		t.Fatalf("retire = %+v, want not running", res)
	}
	if got := f.got(); len(got) != 0 {
		t.Fatalf("keys or closes sent for a session nothing runs: %v", got)
	}
	res = n.ask("session.stop", "../etc/passwd", nil)
	if !strings.Contains(res.message, "invalid session id") {
		t.Fatalf("stop of a path-shaped id = %+v, want refused", res)
	}
}

func TestHerdrRetireGuardedActivityVersion(t *testing.T) {
	cwd := t.TempDir()
	n := startNodeWith(t, nil, map[string]any{sidA: map[string]any{"launcher": "cc", "cwd": cwd, "model": "opus"}})
	n.mu.Lock()
	n.heard = n.saveStatePut
	n.mu.Unlock()
	f := n.listenTerminal()
	home := filepath.Dir(n.codexHome)
	updatedAt := time.Date(2026, 11, 26, 0, 10, 0, 0, time.UTC)
	transcriptPath := filepath.Join(claudeProjectDir(home, cwd), sidA+".jsonl")
	writeClaudeTranscriptAt(t, home, cwd, sidA, updatedAt,
		`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]},"uuid":"a1","parentUuid":"u1"}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","durationMs":1000}`)
	f.configureClaude(sidA, proto.StatusDone, cwd)
	n.configure()
	row := n.row(sidA)
	if row.Rev == 0 || row.UpdatedAt.IsZero() {
		t.Fatalf("expected populated rev and updated_at, got %+v", row)
	}

	// 0. Guarded retire requires close_terminal=true.
	answer := n.call("session.retire_guarded", map[string]any{
		"session_id":          sidA,
		"close_terminal":      false,
		"expected_rev":        row.Rev,
		"has_expected_rev":    true,
		"expected_updated_at": row.UpdatedAt,
		"expected_pane_id":    "w1:p1",
	})
	if answer.code != termflow.NotRetirable {
		t.Fatalf("close_terminal=false: got %v, want not_retirable", answer)
	}

	// 1. Mismatched expected pane refuses without touching terminal.
	answer = n.call("session.retire_guarded", map[string]any{
		"session_id":          sidA,
		"close_terminal":      true,
		"expected_rev":        row.Rev,
		"has_expected_rev":    true,
		"expected_updated_at": row.UpdatedAt,
		"expected_pane_id":    "w1:p99",
	})
	if answer.code != termflow.NotRetirable {
		t.Fatalf("pane mismatch: got %v, want not_retirable", answer)
	}
	if got := f.got(); len(got) != 0 {
		t.Fatalf("pane mismatch touched terminal: %v", got)
	}

	// 2. Concurrent status change to working (observed via strict host refresh) refuses without touching terminal.
	f.configureClaude(sidA, proto.StatusWorking, cwd)
	answer = n.call("session.retire_guarded", map[string]any{
		"session_id":          sidA,
		"close_terminal":      true,
		"expected_rev":        row.Rev,
		"has_expected_rev":    true,
		"expected_updated_at": row.UpdatedAt,
		"expected_pane_id":    "w1:p1",
	})
	if answer.code != termflow.NotRetirable {
		t.Fatalf("working transition: got %v, want not_retirable", answer)
	}
	if got := f.got(); len(got) != 0 {
		t.Fatalf("working transition touched terminal: %v", got)
	}

	// Restore idle status in host snapshot, then simulate concurrent transcript write (activity version change).
	f.configureClaude(sidA, proto.StatusDone, cwd)
	n.row(sidA)

	newerAt := updatedAt.Add(time.Minute)
	writeClaudeTranscriptAt(t, home, cwd, sidA, newerAt,
		`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]},"uuid":"a1","parentUuid":"u1"}`,
		`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"new work"},"uuid":"u2"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]},"uuid":"a2","parentUuid":"u2"}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d2","parentUuid":"a2","durationMs":1000}`)
	answer = n.call("session.retire_guarded", map[string]any{
		"session_id":          sidA,
		"close_terminal":      true,
		"expected_rev":        row.Rev,
		"has_expected_rev":    true,
		"expected_updated_at": row.UpdatedAt,
		"expected_pane_id":    "w1:p1",
	})
	if answer.code != termflow.NotRetirable {
		t.Fatalf("concurrent transcript rev change: got %v, want not_retirable", answer)
	}
	if got := f.got(); len(got) != 0 {
		t.Fatalf("rev change touched terminal: %v", got)
	}

	// 3. Matching fresh rev, updated_at, and pane closes cleanly and confirms guard_verified.
	st, statErr := os.Stat(transcriptPath)
	if statErr != nil {
		t.Fatal(statErr)
	}
	answer = n.call("session.retire_guarded", map[string]any{
		"session_id":          sidA,
		"close_terminal":      true,
		"expected_rev":        st.Size(),
		"has_expected_rev":    true,
		"expected_updated_at": newerAt,
		"expected_pane_id":    "w1:p1",
	})
	var res map[string]any
	if answer.code != "" || answer.message != "" || json.Unmarshal([]byte(answer.result), &res) != nil || res["closed"] != true || res["guard_verified"] != true {
		t.Fatalf("matching guarded retire: %v, %v", res, answer)
	}
	if got := f.typedMethods("tab.close"); len(got) != 1 || !strings.Contains(got[0], `"tab_id":"w1:t1"`) {
		t.Fatalf("expected tab.close after matching guard, got %v", got)
	}
}
