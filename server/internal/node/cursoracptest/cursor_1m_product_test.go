//go:build !windows

package cursoracptest_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func snapshotStateSessions(h *standaloneHarness) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]any, len(h.sessions))
	for k, v := range h.sessions {
		var parsed any
		if json.Unmarshal(v, &parsed) == nil {
			out[k] = parsed
		}
	}
	return out
}

func snapshotCursorTrustFiles(cursorRoot string) map[string]string {
	out := map[string]string{}
	matches, _ := filepath.Glob(filepath.Join(cursorRoot, "projects", "*", ".workspace-trusted"))
	for _, p := range matches {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		out[p] = hex.EncodeToString(sum[:])
	}
	return out
}

func TestCursorACPProductSelect1MStale300KAndFullRestart(t *testing.T) {
	traceFile := filepath.Join(t.TempDir(), "acp-trace.jsonl")
	t.Setenv("FAKE_CURSOR_ACP_SCENARIO", "1m_context")
	t.Setenv("FAKE_CURSOR_ACP_TRACE", traceFile)
	t.Setenv("FAKE_CURSOR_ACP_UUID", "33333333-2222-4333-8444-555555555555")
	t.Setenv("FAKE_CURSOR_MODELS_OUTPUT", "gemini-4-neon - Gemini Neon\ngemini-4-neon-high - Gemini Neon High\n")

	home := shortTempDir(t, "ca-1m-")
	dir := filepath.Join(home, ".persona")
	cwd := t.TempDir()

	// Node #1: discover [1m], start session selecting [1m]+high, verify stale 300k usage_update does not downgrade.
	h1 := startStandaloneCursorNode(t, standaloneOpts{home: home, dir: dir})

	var modelsRes proto.LauncherModels
	h1.mustCall("launchers.models", map[string]any{
		"name":       "cursor",
		"agent_type": "cursor",
		"refresh":    true,
	}, &modelsRes)
	var found1M bool
	for _, m := range modelsRes.Models {
		if m.ID == "gemini-4-neon[1m]" && m.ContextWindow == 1_000_000 {
			found1M = true
			break
		}
	}
	if !found1M {
		t.Fatalf("launchers.models did not expose gemini-4-neon[1m] with ContextWindow=1000000: %+v", modelsRes.Models)
	}

	var startRes struct {
		Session proto.Session `json:"session"`
	}
	h1.mustCall("session.start", map[string]any{
		"launcher": "cursor",
		"cwd":      cwd,
		"model":    "gemini-4-neon[1m]",
		"effort":   "high",
		"prompt":   "turn-1",
	}, &startRes)
	sid := startRes.Session.SessionID
	if sid == "" {
		t.Fatal("session.start returned empty session_id")
	}

	waitUntil(t, 10*time.Second, "turn 1 done with 1M context window", func() bool {
		row := h1.findSessionRow(sid)
		return row != nil && row.Status == "done" && row.ContextWindow == 1_000_000
	})
	row1 := h1.findSessionRow(sid)
	if row1 == nil || row1.ContextWindow != 1_000_000 || !strings.Contains(row1.Model, "[1m]") {
		t.Fatalf("Node #1 session row after stale 300k usage_update = %+v, want [1m] and ContextWindow=1000000", row1)
	}

	persisted := snapshotStateSessions(h1)
	// Full Node #1 + cursor-agent acp teardown.
	h1.stop()

	// Node #2: cold restart with persisted hub state; send turn 2 so session/load runs and re-applies context=1m.
	h2 := startStandaloneCursorNode(t, standaloneOpts{
		home:          home,
		dir:           dir,
		stateSessions: persisted,
	})
	h2.mustCall("session.send", map[string]any{
		"session_id": sid,
		"text":       "turn-2",
	}, nil)

	waitUntil(t, 10*time.Second, "turn 2 echo and 1M context window after full restart", func() bool {
		row := h2.findSessionRow(sid)
		if row == nil || row.Status != "done" || row.ContextWindow != 1_000_000 {
			return false
		}
		for _, it := range h2.sessionItems(sid) {
			if strings.Contains(it.Text, "echo:turn-2") {
				return true
			}
		}
		return false
	})
	row2 := h2.findSessionRow(sid)
	if row2 == nil || row2.ContextWindow != 1_000_000 || !strings.Contains(row2.Model, "[1m]") {
		t.Fatalf("Node #2 session row after full restart = %+v, want [1m] and ContextWindow=1000000", row2)
	}

	// Verify ACP trace saw session/load followed by session/set_config_option(context=1m).
	events := readTrace(t, traceFile)
	loadIdx := -1
	reapplyIdx := -1
	for i, ev := range events {
		if ev["event"] == "session/load" {
			loadIdx = i
		}
		if loadIdx >= 0 && ev["event"] == "session/set_config_option" && ev["configId"] == "context" && ev["value"] == "1m" {
			reapplyIdx = i
		}
	}
	if loadIdx < 0 || reapplyIdx < 0 {
		t.Fatalf("expected session/load followed by session/set_config_option(context=1m) in trace, got %+v", events)
	}
}

func TestCursorACPRealProductSelect1MRestartReports1M(t *testing.T) {
	if os.Getenv("PERSONA_REAL_CURSOR_ACP") != "1" {
		t.Skip("set PERSONA_REAL_CURSOR_ACP=1 to run isolated real-MBP select-1M -> restart -> report-1000000 E2E")
	}
	realHome := os.Getenv("PERSONA_REAL_CURSOR_USER_HOME")
	if realHome == "" {
		var err error
		realHome, err = os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
	}
	realCursorRoot := filepath.Join(realHome, ".cursor")
	beforeTrust := snapshotCursorTrustFiles(realCursorRoot)

	// Isolated Persona home; never touches ~/.persona or production config.
	// Use an already-trusted workspace dir (defaulting to realHome) in read-only plan mode
	// so real cursor-agent acp session.start does not require mutating .workspace-trusted.
	isoHome := shortTempDir(t, "ca-real1m-")
	isoPersonaDir := filepath.Join(isoHome, ".persona")
	cwd := os.Getenv("PERSONA_REAL_CURSOR_TRUSTED_CWD")
	if cwd == "" {
		cwd = realHome
	}

	// Node #1
	h1 := startStandaloneCursorNode(t, standaloneOpts{
		home:          isoHome,
		dir:           isoPersonaDir,
		useRealCursor: true,
	})

	var modelsRes proto.LauncherModels
	modelsCtx, modelsCancel := context.WithTimeout(h1.ctx, 45*time.Second)
	err := h1.peer.Call(modelsCtx, "launchers.models", map[string]any{
		"name":       "cursor",
		"agent_type": "cursor",
		"refresh":    true,
	}, &modelsRes)
	modelsCancel()
	if err != nil {
		t.Fatalf("launchers.models: %v", err)
	}
	var found1M bool
	for _, m := range modelsRes.Models {
		if m.ID == "gemini-4-neon[1m]" && m.ContextWindow == 1_000_000 {
			found1M = true
			break
		}
	}
	if !found1M {
		t.Fatalf("real launchers.models did not expose gemini-4-neon[1m] (1M): %+v", modelsRes.Models)
	}

	var startRes struct {
		Session proto.Session `json:"session"`
	}
	h1.mustCall("session.start", map[string]any{
		"launcher":        "cursor",
		"cwd":             cwd,
		"model":           "gemini-4-neon[1m]",
		"effort":          "high",
		"permission_mode": proto.ModePlan,
		"prompt":          "Reply with exactly OK1",
	}, &startRes)
	sid := startRes.Session.SessionID
	if sid == "" {
		t.Fatal("real session.start returned empty session_id")
	}

	waitUntil(t, 60*time.Second, "real turn 1 done with 1M context window", func() bool {
		row := h1.findSessionRow(sid)
		return row != nil && row.Status == "done" && row.ContextWindow == 1_000_000
	})
	row1 := h1.findSessionRow(sid)
	t.Logf("Node #1 done: sid=%s model=%s effort=%s context_window=%v status=%s", sid, row1.Model, row1.Effort, row1.ContextWindow, row1.Status)

	persisted := snapshotStateSessions(h1)
	h1.stop()

	// Node #2: cold restart with persisted state, send turn 2 so session/load runs.
	h2 := startStandaloneCursorNode(t, standaloneOpts{
		home:          isoHome,
		dir:           isoPersonaDir,
		useRealCursor: true,
		stateSessions: persisted,
	})
	h2.mustCall("session.send", map[string]any{
		"session_id": sid,
		"text":       "Reply with exactly OK2",
	}, nil)

	waitUntil(t, 60*time.Second, "real turn 2 done with 1M context window after full restart", func() bool {
		row := h2.findSessionRow(sid)
		if row == nil || row.Status != "done" || row.ContextWindow != 1_000_000 {
			return false
		}
		for _, it := range h2.sessionItems(sid) {
			if strings.Contains(it.Text, "OK2") {
				return true
			}
		}
		return false
	})
	row2 := h2.findSessionRow(sid)
	t.Logf("Node #2 done: sid=%s model=%s effort=%s context_window=%v status=%s", sid, row2.Model, row2.Effort, row2.ContextWindow, row2.Status)

	// Verify our catalog probe and ACP session did not modify any existing .workspace-trusted
	// file or create a trust entry for persona-models-* or our isolated test directories.
	// (Ignore unrelated persona-cursor-usage-* entries created by the host's own personad daemon.)
	afterTrust := snapshotCursorTrustFiles(realCursorRoot)
	for k, v := range beforeTrust {
		if afterTrust[k] != v {
			t.Fatalf(".workspace-trusted modified: %s", k)
		}
	}
	for k := range afterTrust {
		if _, existed := beforeTrust[k]; existed {
			continue
		}
		if strings.Contains(k, "persona-cursor-usage-") {
			continue
		}
		t.Fatalf("unexpected new .workspace-trusted created: %s", k)
	}
}
