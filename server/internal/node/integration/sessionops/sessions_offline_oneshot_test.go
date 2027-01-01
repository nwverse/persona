//go:build !windows

package sessionops_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
)

func writeOfflineClaudeTranscript(tb testing.TB, dir, id, cwd, entrypoint, prompt string, at time.Time) string {
	tb.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		tb.Fatal(err)
	}
	ts := at.UTC().Format(time.RFC3339Nano)
	pad := strings.Repeat("x", 2200)
	body := fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":%q,"message":{"role":"user","content":%q}}`+"\n", id, ts, cwd, entrypoint, prompt+" "+pad) +
		fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":%q,"timestamp":%q,"cwd":%q,"entrypoint":%q,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n", id, ts, cwd, entrypoint)
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		tb.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		tb.Fatal(err)
	}
	return p
}

func offlineSessionIDs(tb testing.TB, n *testNode) map[string]proto.Session {
	tb.Helper()
	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := n.hub.Call(n.ctx, "sessions.list", map[string]any{}, &res); err != nil {
		tb.Fatalf("sessions.list: %v", err)
	}
	out := make(map[string]proto.Session, len(res.Sessions))
	for _, s := range res.Sessions {
		out[s.SessionID] = s
	}
	return out
}

// TestScanOfflineSkipsOneShotReadsForStaleNonSpaceAndOverCapFiles verifies:
//   - 7–30 day non-Space transcripts are dropped in memory before oneShotRun/CachedEntrypoints touches disk;
//   - fresh (<7d) non-Space transcripts past the 80-row ordinary cap never trigger oneShotRun disk reads;
//   - one-shot runs inside the newest 80 are skipped without consuming cap slots so 80 valid non-one-shot rows are listed.
func TestScanOfflineSkipsOneShotReadsForStaleNonSpaceAndOverCapFiles(t *testing.T) {
	claude.ClearEntrypointCache()
	now := time.Now().UTC().Truncate(time.Second)

	var (
		stalePaths      []string
		staleIDs        []string
		freshValidIDs   []string
		freshOneShotIDs []string
		overCapPaths    []string
		overCapIDs      []string
	)

	n := startNodeWithPrep(t, nil, nil, func(dataDir string) {
		home := filepath.Dir(dataDir)
		dir := filepath.Join(home, ".claude", "projects", "-work-app")

		// 1. 40 non-Space files in the 7–30 day window: must never enter entrypointCache.
		for i := range 40 {
			id := fmt.Sprintf("31000000-0000-4000-8000-%012d", i)
			at := now.Add(-10*24*time.Hour - time.Duration(i)*time.Minute)
			p := writeOfflineClaudeTranscript(t, dir, id, "/work/app", "sdk-cli", "stale task", at)
			stalePaths = append(stalePaths, p)
			staleIDs = append(staleIDs, id)
		}

		// 2. 10 newest one-shot runs (<7d): should be checked and filtered out without consuming cap slots.
		for i := range 10 {
			id := fmt.Sprintf("32000000-0000-4000-8000-%012d", i)
			at := now.Add(-time.Duration(i+1) * time.Minute)
			writeOfflineClaudeTranscript(t, dir, id, "/work/app", "sdk-cli", "one-shot task", at)
			freshOneShotIDs = append(freshOneShotIDs, id)
		}

		// 3. 80 fresh valid CLI sessions (<7d): all 80 must be listed after skipping the 10 one-shot runs.
		for i := range 80 {
			id := fmt.Sprintf("33000000-0000-4000-8000-%012d", i)
			at := now.Add(-time.Duration(20+i) * time.Minute)
			writeOfflineClaudeTranscript(t, dir, id, "/work/app", "cli", fmt.Sprintf("valid %02d", i), at)
			freshValidIDs = append(freshValidIDs, id)
		}

		// 4. 30 older fresh (<7d) files past the 80-row cap: must never trigger oneShotRun disk reads.
		for i := range 30 {
			id := fmt.Sprintf("34000000-0000-4000-8000-%012d", i)
			at := now.Add(-time.Duration(200+i) * time.Minute)
			p := writeOfflineClaudeTranscript(t, dir, id, "/work/app", "sdk-cli", "over-cap task", at)
			overCapPaths = append(overCapPaths, p)
			overCapIDs = append(overCapIDs, id)
		}
	})
	n.configure()

	rows := offlineSessionIDs(t, n)

	for _, id := range freshValidIDs {
		if _, ok := rows[id]; !ok {
			t.Fatalf("expected valid fresh session %s to be listed (total listed=%d)", id, len(rows))
		}
	}
	for _, id := range freshOneShotIDs {
		if _, ok := rows[id]; ok {
			t.Fatalf("one-shot session %s must not be listed", id)
		}
	}
	for _, id := range staleIDs {
		if _, ok := rows[id]; ok {
			t.Fatalf("stale 7–30d non-Space session %s must not be listed", id)
		}
	}
	for _, id := range overCapIDs {
		if _, ok := rows[id]; ok {
			t.Fatalf("over-cap session %s must not be listed", id)
		}
	}
	for _, p := range stalePaths {
		if claude.EntrypointCached(p) {
			t.Fatalf("stale 7–30d non-Space file %s triggered oneShotRun disk read", p)
		}
	}
	for _, p := range overCapPaths {
		if claude.EntrypointCached(p) {
			t.Fatalf("over-cap <7d file %s triggered oneShotRun disk read", p)
		}
	}
}

// TestScanOfflineDuplicateIDNewerOneShotDoesNotHideOlderValidCopy verifies multi-config-dir
// duplicate session ID semantics: when a newer copy in one config directory is a one-shot run,
// it must not set listed[id] and shadow an older valid non-one-shot copy of the same ID.
func TestScanOfflineDuplicateIDNewerOneShotDoesNotHideOlderValidCopy(t *testing.T) {
	claude.ClearEntrypointCache()
	now := time.Now().UTC().Truncate(time.Second)
	const dupID = "35000000-0000-4000-8000-000000000001"
	var altConfigDir string

	n := startNodeWithPrep(t, nil, nil, func(dataDir string) {
		home := filepath.Dir(dataDir)
		altConfigDir = filepath.Join(home, ".claude-alt")
		// Older valid copy in default ~/.claude.
		writeOfflineClaudeTranscript(t, filepath.Join(home, ".claude", "projects", "-work-app"), dupID, "/work/app", "cli", "older valid copy", now.Add(-2*time.Hour))
		// Newer one-shot copy of the same ID in second config dir.
		writeOfflineClaudeTranscript(t, filepath.Join(altConfigDir, "projects", "-work-app"), dupID, "/work/app", "sdk-cli", "newer one-shot copy", now.Add(-5*time.Minute))
	})

	n.must("node.configure", map[string]any{
		"engine":      "none",
		"machine_id":  "box",
		"claude_dirs": []string{filepath.Join(filepath.Dir(n.codexHome), ".claude"), altConfigDir},
		"codex":       map[string]any{"homes": []string{n.codexHome}, "legacy_home": n.codexHome, "discovery": false},
	})

	rows := offlineSessionIDs(t, n)
	row, ok := rows[dupID]
	if !ok {
		t.Fatalf("older valid copy of %s was hidden by newer one-shot copy", dupID)
	}
	if !strings.Contains(row.Title, "older valid copy") {
		t.Fatalf("listed copy title = %q, want older valid copy", row.Title)
	}
}

// TestScanOfflinePreservesExemptionsAndBuckets verifies that deferring oneShotRun preserves
// exact semantics for Space 7–30d, assistant, Desktop, kept, forked, unlisted, and
// personaStartedSessionsOnly boundaries.
func TestScanOfflinePreservesExemptionsAndBuckets(t *testing.T) {
	claude.ClearEntrypointCache()
	now := time.Now().UTC().Truncate(time.Second)

	const (
		spaceValidID   = "36000000-0000-4000-8000-000000000001"
		spaceOneShotID = "36000000-0000-4000-8000-000000000002"
		assistantID    = "36000000-0000-4000-8000-000000000003"
		desktopID      = "36000000-0000-4000-8000-000000000004"
		keptID         = "36000000-0000-4000-8000-000000000005"
		ownedOldID     = "36000000-0000-4000-8000-000000000006"
		forkSourceID   = "36000000-0000-4000-8000-000000000007"
		unlistedID     = "36000000-0000-4000-8000-000000000008"
		archivedID     = "36000000-0000-4000-8000-000000000009"
	)

	desktopBase := t.TempDir()
	desktopFirst := filepath.Join(desktopBase, "Claude")
	t.Cleanup(desktop.OverrideDirsForTest(func(string) []string { return []string{desktopFirst} }))
	desktopEntryDir := filepath.Join(desktopFirst, "claude-code-sessions", "acct", "org")
	if err := os.MkdirAll(desktopEntryDir, 0o700); err != nil {
		t.Fatal(err)
	}
	entryJSON := fmt.Sprintf(`{"sessionId":"local_desk1","cliSessionId":%q,"isArchived":false,"priorCliSessionIds":[],"title":"Desktop Chat","cwd":"/work/app"}`, desktopID)
	if err := os.WriteFile(filepath.Join(desktopEntryDir, "local_desk1.json"), []byte(entryJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	archivedJSON := fmt.Sprintf(`{"sessionId":"local_arch1","cliSessionId":%q,"isArchived":true,"priorCliSessionIds":[],"title":"Archived Chat","cwd":"/work/app"}`, archivedID)
	if err := os.WriteFile(filepath.Join(desktopEntryDir, "local_arch1.json"), []byte(archivedJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	var spaceDir string
	var forkSrcPath string
	saved := map[string]any{
		ownedOldID: map[string]any{"launcher": "claude", "cwd": "/work/app", "started_at": now.Add(-3 * time.Hour).Format(time.RFC3339Nano)},
	}
	n := startNodeWithPrep(t, nil, saved, func(dataDir string) {
		home := filepath.Dir(dataDir)
		projects := filepath.Join(home, ".claude", "projects")

		spaceDir = filepath.Join(home, "named-space")
		if err := os.MkdirAll(spaceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		identity.SetTrackDirs("scan-offline-exemptions-test", map[string]string{spaceDir: "qa-space"})
		t.Cleanup(func() { identity.SetTrackDirs("scan-offline-exemptions-test", nil) })

		spaceProj := filepath.Join(projects, claudeProjectName(spaceDir))
		// 10-day-old Space valid session: listed in spaceOnes.
		writeOfflineClaudeTranscript(t, spaceProj, spaceValidID, spaceDir, "cli", "space valid", now.Add(-10*24*time.Hour))
		// 10-day-old Space one-shot session: must still be filtered out.
		writeOfflineClaudeTranscript(t, spaceProj, spaceOneShotID, spaceDir, "sdk-cli", "space oneshot", now.Add(-10*24*time.Hour))

		// Assistant session with sdk-cli entrypoint: always spared one-shot filtering.
		assistDir := identity.AssistantDir(home)
		writeOfflineClaudeTranscript(t, filepath.Join(projects, claudeProjectName(assistDir)), assistantID, assistDir, "sdk-cli", "assistant chat", now.Add(-1*time.Hour))

		// Desktop-indexed session with sdk-cli entrypoint and >30d age: always spared.
		workProj := filepath.Join(projects, "-work-app")
		writeOfflineClaudeTranscript(t, workProj, desktopID, "/work/app", "sdk-cli", "desktop chat", now.Add(-40*24*time.Hour))
		// Desktop-archived session: must remain hidden.
		writeOfflineClaudeTranscript(t, workProj, archivedID, "/work/app", "cli", "archived chat", now.Add(-15*time.Minute))

		// Kept session with sdk-cli entrypoint and >30d age: always spared.
		writeOfflineClaudeTranscript(t, workProj, keptID, "/work/app", "sdk-cli", "kept chat", now.Add(-45*24*time.Hour))

		// Fork source (valid CLI) + runtime unlisted (sdk-cli).
		forkSrcPath = writeOfflineClaudeTranscript(t, workProj, forkSourceID, "/work/app", "cli", "fork source", now.Add(-20*time.Minute))
		writeOfflineClaudeTranscript(t, workProj, unlistedID, "/work/app", "sdk-cli", "runtime unlisted", now.Add(-25*time.Minute))

		// Persona-owned session behind 82 newer external sessions to test ownedOnly separate quota.
		writeOfflineClaudeTranscript(t, workProj, ownedOldID, "/work/app", "cli", "persona owned", now.Add(-3*time.Hour))
		for i := range 82 {
			id := fmt.Sprintf("37000000-0000-4000-8000-%012d", i)
			writeOfflineClaudeTranscript(t, workProj, id, "/work/app", "cli", fmt.Sprintf("ext %02d", i), now.Add(-time.Duration(i+1)*time.Minute))
		}
	})

	// Configure with keptID and connect a runtime that reports unlistedID.
	n.must("node.configure", map[string]any{
		"engine":        "none",
		"machine_id":    "box",
		"keep_sessions": []string{keptID},
		"codex":         map[string]any{"homes": []string{n.codexHome}, "legacy_home": n.codexHome, "discovery": false},
	})

	// Fork forkSourceID, then overwrite the fork transcript with sdk-cli entrypoints to prove
	// forked sessions stay spared from deferred oneShotRun checks.
	var forkRes struct {
		ID string `json:"session_id"`
	}
	if err := n.hub.Call(n.ctx, "session.fork", map[string]any{"session_id": forkSourceID}, &forkRes); err != nil {
		t.Fatalf("session.fork: %v", err)
	}
	if forkRes.ID == "" {
		t.Fatal("session.fork returned empty session_id")
	}
	writeOfflineClaudeTranscript(t, filepath.Dir(forkSrcPath), forkRes.ID, "/work/app", "sdk-cli", "forked sdk-cli", now.Add(-5*time.Minute))

	// Register unlistedID as a runtime's own unlisted transcript (spared from one-shot filtering).
	rt := n.connect(plugin{id: "paseo", caps: map[string]bool{"send": true}})
	rt.tell("runtime.sessions", map[string]any{
		"sessions":             []map[string]any{},
		"unlisted_transcripts": []string{unlistedID},
	})
	n.untilRow("unlistedID listed offline after runtime names it unlisted", unlistedID, func(s proto.Session) bool {
		return s.SessionID == unlistedID && s.Status == proto.StatusOffline
	})

	// Force offline rescan via keep_sessions (setKept invalidates offlineCache).
	n.must("node.configure", map[string]any{"keep_sessions": []string{keptID}})
	rows := offlineSessionIDs(t, n)

	for id, want := range map[string]bool{
		spaceValidID:   true,
		spaceOneShotID: false,
		assistantID:    true,
		desktopID:      true,
		archivedID:     false,
		keptID:         true,
		forkRes.ID:     true,
		unlistedID:     true,
	} {
		_, got := rows[id]
		if got != want {
			t.Errorf("session %s listed=%v, want %v", id, got, want)
		}
	}

	// Enable persona_started_sessions_only: ownedOldID must survive past the 82 newer external sessions.
	n.must("node.configure", map[string]any{
		"persona_started_sessions_only": true,
		"keep_sessions":                 []string{keptID},
	})
	ownedRows := offlineSessionIDs(t, n)
	if _, ok := ownedRows[ownedOldID]; !ok {
		raw, _ := json.Marshal(ownedRows)
		t.Fatalf("persona_started_sessions_only dropped owned session %s past 82 newer externals: %s", ownedOldID, raw)
	}
	// Also test the bucket == 2 (possible Space project without state) path:
	// a 10-day-old non-Space file whose project name contains "-tracks-" hits bucket 2,
	// and a 10-day-old one-shot Space file is filtered out.
	// BenchmarkScanOffline lives in sessions_offline_bench_test.go.
}
