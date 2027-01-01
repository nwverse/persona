//go:build !windows

package sessionops_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// TestSessionsHistoryBoundedConcurrentColdScan verifies that high-fanout local cold scans
// (Claude agent, Claude assistant, Codex agent, and Codex assistant) stay race-free under -race,
// return deterministic newest-first ordering across repeated cold and warm calls, and honor ctx
// cancellation promptly.
func TestSessionsHistoryBoundedConcurrentColdScan(t *testing.T) {
	const count = 24
	base := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)

	var (
		wantClaude       []string
		wantClaudeAssist []string
		wantCodex        []string
		wantCodexAssist  []string
	)

	n := startNodeWithPrep(t, nil, nil, func(dataDir string) {
		home := filepath.Dir(dataDir)
		codexHome := filepath.Join(home, ".codex")
		pad := strings.Repeat("x", 2200)

		// 1. Claude non-assistant transcripts (>2048 bytes each so the small-file probe filter keeps them).
		claudeDir := filepath.Join(home, ".claude", "projects", "-work-project")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range count {
			id := fmt.Sprintf("11111111-1111-4111-8111-%012x", i)
			at := base.Add(time.Duration(i) * time.Minute)
			writeHistoryClaudeTranscript(t, claudeDir, id, "/work/project", fmt.Sprintf("agent task %02d %s", i, pad), at)
			wantClaude = append(wantClaude, id)
		}

		// 2. Claude assistant transcripts in this node's own assistant project directory.
		assistDir := identity.AssistantDir(home)
		assistProject := filepath.Join(home, ".claude", "projects", claudeProjectName(assistDir))
		if err := os.MkdirAll(assistProject, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range count {
			id := fmt.Sprintf("22222222-2222-4222-8222-%012x", i)
			at := base.Add(time.Duration(i) * time.Minute)
			writeHistoryClaudeTranscript(t, assistProject, id, assistDir, fmt.Sprintf("assistant chat %02d %s", i, pad), at)
			wantClaudeAssist = append(wantClaudeAssist, id)
		}

		// 3. Codex non-assistant rollouts (live + archived).
		for i := range count {
			id := fmt.Sprintf("019a0000-1000-7000-8000-%012x", i)
			at := base.Add(time.Duration(i) * time.Minute)
			dir := filepath.Join(codexHome, "sessions", at.Format("2006/01/02"))
			if i%3 == 0 {
				dir = filepath.Join(codexHome, "archived_sessions")
			}
			writeHistoryCodexRollout(t, dir, id, "/work/project", fmt.Sprintf("codex task %02d", i), at)
			wantCodex = append(wantCodex, id)
		}

		// 4. Codex assistant rollouts (live + archived).
		for i := range count {
			id := fmt.Sprintf("019a0000-2000-7000-8000-%012x", i)
			at := base.Add(time.Duration(i) * time.Minute)
			dir := filepath.Join(codexHome, "sessions", at.Format("2006/01/02"))
			if i%4 == 0 {
				dir = filepath.Join(codexHome, "archived_sessions")
			}
			writeHistoryCodexRollout(t, dir, id, assistDir, fmt.Sprintf("codex assistant %02d", i), at)
			wantCodexAssist = append(wantCodexAssist, id)
		}
	})

	home := filepath.Dir(n.codexHome)
	assistDir := identity.AssistantDir(home)
	n.restart(func(saved map[string]any) {
		for _, id := range wantCodexAssist {
			saved[id] = map[string]any{"cwd": assistDir, "launcher": "codex"}
		}
	})
	if err := n.hub.Call(n.ctx, "node.configure", map[string]any{
		"engine":     "none",
		"machine_id": "box",
		"codex":      map[string]any{"homes": []string{n.codexHome}, "legacy_home": n.codexHome, "discovery": false},
	}, nil); err != nil {
		t.Fatal(err)
	}

	since := base.Add(-time.Hour).Format(time.RFC3339Nano)
	until := base.Add(2 * time.Hour).Format(time.RFC3339Nano)

	callHistory := func(params map[string]any) historywire.Answer {
		t.Helper()
		var ans historywire.Answer
		if err := n.hub.Call(n.ctx, "sessions.history", params, &ans); err != nil {
			t.Fatalf("sessions.history %v: %v", params, err)
		}
		if !ans.Complete {
			t.Fatalf("sessions.history %v returned Complete=false: %+v", params, ans.Sources)
		}
		return ans
	}

	// Check Claude non-assistant: cold scan + warm repeat must match newest-first order.
	coldClaude := callHistory(map[string]any{"since": since, "until": until, "source": "claude", "limit": 200})
	warmClaude := callHistory(map[string]any{"since": since, "until": until, "source": "claude", "limit": 200})
	assertReverseIDs(t, "claude cold", coldClaude.Rows, wantClaude)
	assertReverseIDs(t, "claude warm", warmClaude.Rows, wantClaude)

	// Check Codex non-assistant: cold scan + warm repeat.
	coldCodex := callHistory(map[string]any{"since": since, "until": until, "source": "codex", "limit": 200})
	warmCodex := callHistory(map[string]any{"since": since, "until": until, "source": "codex", "limit": 200})
	assertReverseIDs(t, "codex cold", coldCodex.Rows, wantCodex)
	assertReverseIDs(t, "codex warm", warmCodex.Rows, wantCodex)

	// Check Assistant history (Claude + Codex assistant combined): cold + warm.
	coldAssist := callHistory(map[string]any{"since": since, "until": until, "assistant": true, "limit": 200})
	warmAssist := callHistory(map[string]any{"since": since, "until": until, "assistant": true, "limit": 200})
	if len(coldAssist.Rows) != len(wantClaudeAssist)+len(wantCodexAssist) {
		t.Fatalf("assistant cold rows = %d, want %d", len(coldAssist.Rows), len(wantClaudeAssist)+len(wantCodexAssist))
	}
	if len(warmAssist.Rows) != len(coldAssist.Rows) {
		t.Fatalf("assistant warm rows = %d, want %d", len(warmAssist.Rows), len(coldAssist.Rows))
	}
	for i := range coldAssist.Rows {
		if coldAssist.Rows[i].Session.SessionID != warmAssist.Rows[i].Session.SessionID {
			t.Fatalf("assistant order mismatch at %d: cold=%s warm=%s",
				i, coldAssist.Rows[i].Session.SessionID, warmAssist.Rows[i].Session.SessionID)
		}
	}

	// Check pre-canceled ctx returns context error instead of Complete=true partial results.
	canceledCtx, cancel := context.WithCancel(n.ctx)
	cancel()
	var canceledAns historywire.Answer
	if err := n.hub.Call(canceledCtx, "sessions.history", map[string]any{
		"since": since, "until": until, "assistant": true, "limit": 200,
	}, &canceledAns); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled sessions.history err = %v, want context.Canceled", err)
	}
}

func writeHistoryClaudeTranscript(t *testing.T, dir, id, cwd, prompt string, at time.Time) {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339Nano)
	body := fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":"cli","message":{"role":"user","content":%q}}`+"\n", id, ts, cwd, prompt) +
		fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":"cli","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n", id, ts, cwd)
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func writeHistoryCodexRollout(t *testing.T, dir, id, cwd, prompt string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := at.UTC().Format(time.RFC3339Nano)
	body := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"codex_cli_rs","source":"cli"}}`+"\n", ts, id, cwd) +
		fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"user_message","message":%q}}`+"\n", ts, prompt)
	p := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func claudeProjectName(dir string) string {
	var b strings.Builder
	for _, r := range dir {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func assertReverseIDs(t *testing.T, label string, rows []historywire.Row, oldestFirst []string) {
	t.Helper()
	if len(rows) != len(oldestFirst) {
		t.Fatalf("%s: got %d rows, want %d", label, len(rows), len(oldestFirst))
	}
	for i, r := range rows {
		want := oldestFirst[len(oldestFirst)-1-i]
		if r.Session.SessionID != want {
			t.Fatalf("%s: row[%d] = %s, want %s", label, i, r.Session.SessionID, want)
		}
	}
}
