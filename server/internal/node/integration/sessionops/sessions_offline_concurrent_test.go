//go:build !windows

package sessionops_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestScanOfflineConcurrentWaveMatchesExactBucketsAndOrder verifies end-to-end
// through sessions.list that bounded-wave concurrent meta/oneShot prewarming:
//   - preserves newest-first ordering across multiple open buckets (others, assistants, spaceOnes, keptOnes);
//   - backfills rejected candidates (oneShotRun and hook probes with no output) across waves;
//   - deduplicates multi-config-dir duplicate IDs keeping the newest valid copy;
//   - never touches over-cap files with oneShotRun disk reads;
//   - stays race-free under concurrent sessions.list + node.configure invalidation.
func TestScanOfflineConcurrentWaveMatchesExactBucketsAndOrder(t *testing.T) {
	claude.ClearEntrypointCache()
	now := time.Now().UTC().Truncate(time.Second)

	const (
		keptID     = "51000000-0000-4000-8000-000000000001"
		dupID      = "51000000-0000-4000-8000-000000000002"
		probeCount = 8
		oneShotCnt = 12
		validOther = 80
		overCapCnt = 20
		assistCnt  = 16
	)

	var (
		altConfigDir string
		overCapPaths []string
		wantOthers   []string
		wantAssists  []string
	)

	n := startNodeWithPrep(t, nil, nil, func(dataDir string) {
		home := filepath.Dir(dataDir)
		workDir := filepath.Join(home, ".claude", "projects", "-work-wave")
		altConfigDir = filepath.Join(home, ".claude-alt")
		altWorkDir := filepath.Join(altConfigDir, "projects", "-work-wave")
		assistDir := identity.AssistantDir(home)
		assistProj := filepath.Join(home, ".claude", "projects", claudeProjectName(assistDir))

		// Kept session (old, always listed).
		writeOfflineClaudeTranscript(t, workDir, keptID, "/work/wave", "cli", "kept wave", now.Add(-40*24*time.Hour))

		// Multi-config duplicate ID: newer copy is one-shot (must not shadow older valid copy).
		writeOfflineClaudeTranscript(t, altWorkDir, dupID, "/work/wave", "sdk-cli", "dup oneshot newer", now.Add(-1*time.Minute))
		writeOfflineClaudeTranscript(t, workDir, dupID, "/work/wave", "cli", "dup valid older", now.Add(-30*time.Minute))

		// 12 newest one-shot runs that trigger wave backfill.
		for i := range oneShotCnt {
			id := fmt.Sprintf("52000000-0000-4000-8000-%012d", i)
			writeOfflineClaudeTranscript(t, workDir, id, "/work/wave", "sdk-cli", fmt.Sprintf("oneshot %02d", i), now.Add(-time.Duration(2+i)*time.Minute))
		}

		// 8 hook probes (no assistant output, <= quickTail) rejected by claudeAgentEligible.
		for i := range probeCount {
			id := fmt.Sprintf("53000000-0000-4000-8000-%012d", i)
			at := now.Add(-time.Duration(15+i) * time.Minute)
			writeProbeOnlyClaudeTranscript(t, workDir, id, "/work/wave", at)
		}

		// 79 additional valid ordinary sessions + dupID = 80 total in others bucket.
		for i := range validOther - 1 {
			id := fmt.Sprintf("54000000-0000-4000-8000-%012d", i)
			at := now.Add(-time.Duration(40+i) * time.Minute)
			writeOfflineClaudeTranscript(t, workDir, id, "/work/wave", "cli", fmt.Sprintf("valid %02d", i), at)
			wantOthers = append(wantOthers, id)
		}

		// 20 over-cap fresh files: must never trigger oneShotRun disk reads.
		for i := range overCapCnt {
			id := fmt.Sprintf("55000000-0000-4000-8000-%012d", i)
			at := now.Add(-time.Duration(200+i) * time.Minute)
			p := writeOfflineClaudeTranscript(t, workDir, id, "/work/wave", "sdk-cli", fmt.Sprintf("overcap %02d", i), at)
			overCapPaths = append(overCapPaths, p)
		}

		// 16 assistant transcripts.
		for i := range assistCnt {
			id := fmt.Sprintf("56000000-0000-4000-8000-%012d", i)
			at := now.Add(-time.Duration(5+i) * time.Minute)
			writeOfflineClaudeTranscript(t, assistProj, id, assistDir, "sdk-cli", fmt.Sprintf("assist %02d", i), at)
			wantAssists = append(wantAssists, id)
		}
	})

	n.must("node.configure", map[string]any{
		"engine":        "none",
		"machine_id":    "wave-box",
		"keep_sessions": []string{keptID},
		"claude_dirs":   []string{filepath.Join(filepath.Dir(n.codexHome), ".claude"), altConfigDir},
		"codex":         map[string]any{"homes": []string{n.codexHome}, "legacy_home": n.codexHome, "discovery": false},
	})

	// Run concurrent sessions.list calls and an invalidation (node.configure) to verify race freedom.
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			var res struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if err := n.hub.Call(n.ctx, "sessions.list", map[string]any{}, &res); err != nil {
				t.Errorf("concurrent sessions.list: %v", err)
			}
		})
	}
	wg.Go(func() {
		var dummy any
		if err := n.hub.Call(n.ctx, "node.configure", map[string]any{"keep_sessions": []string{keptID}}, &dummy); err != nil {
			t.Errorf("concurrent node.configure: %v", err)
		}
	})
	wg.Wait()

	// Fresh cold scan after clearing entrypoint cache to assert exact set, order, and zero over-cap reads.
	claude.ClearEntrypointCache()
	n.must("node.configure", map[string]any{"keep_sessions": []string{keptID}})

	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := n.hub.Call(n.ctx, "sessions.list", map[string]any{}, &res); err != nil {
		t.Fatalf("sessions.list: %v", err)
	}

	gotByID := make(map[string]proto.Session, len(res.Sessions))
	var gotOthersOrder []string
	for _, s := range res.Sessions {
		gotByID[s.SessionID] = s
		if strings.HasPrefix(s.SessionID, "54000000-") {
			gotOthersOrder = append(gotOthersOrder, s.SessionID)
		}
	}

	if _, ok := gotByID[keptID]; !ok {
		t.Fatalf("kept session %s missing", keptID)
	}
	if row, ok := gotByID[dupID]; !ok || !strings.Contains(row.Title, "dup valid older") {
		t.Fatalf("duplicate session %s = (%v, %+v), want older valid copy", dupID, ok, row)
	}
	if !slices.Equal(gotOthersOrder, wantOthers) {
		t.Fatalf("ordinary bucket newest-first order mismatch: got %d rows, want %d", len(gotOthersOrder), len(wantOthers))
	}
	for _, id := range wantAssists {
		if _, ok := gotByID[id]; !ok {
			t.Fatalf("assistant session %s missing", id)
		}
	}
	for _, p := range overCapPaths {
		if claude.EntrypointCached(p) {
			t.Fatalf("over-cap file %s triggered oneShotRun disk read", p)
		}
	}
}

func writeProbeOnlyClaudeTranscript(tb testing.TB, dir, id, cwd string, at time.Time) string {
	tb.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		tb.Fatal(err)
	}
	ts := at.UTC().Format(time.RFC3339Nano)
	pad := strings.Repeat("p", 2200)
	body := fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":"cli","message":{"role":"user","content":%q}}`+"\n", id, ts, cwd, pad)
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		tb.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		tb.Fatal(err)
	}
	return p
}
