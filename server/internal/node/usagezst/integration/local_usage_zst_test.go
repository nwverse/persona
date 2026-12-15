package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
)

// PrepareLocalUsage must read .jsonl.zst rollouts identically to .jsonl and reject streams that hit the decompression cap.
func TestLocalUsageZstEquivalenceAndBombRejection(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	at := now.Add(-10 * time.Minute)
	since, before := now.Add(-time.Hour), now.Add(time.Hour)
	const id = "019b6000-0000-7000-8000-000000000001"

	setupHome := func(compressed bool) (string, string) {
		home := t.TempDir()
		for k, v := range map[string]string{
			"HOME": home, "USERPROFILE": home, "PERSONA_HOME": filepath.Join(home, ".persona"),
			"PERSONA_SESSION_DIR": "", "CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude"),
			"XDG_DATA_HOME": "", "PI_CODING_AGENT_DIR": "", "ANTIGRAVITY_CLI_CONFIG_DIR": "", "PERSONA_OPENCODE_DB": "",
		} {
			t.Setenv(k, v)
		}
		workDir := filepath.Join(home, "work-project")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		ext := ".jsonl"
		if compressed {
			ext = ".jsonl.zst"
		}
		p := filepath.Join(home, ".codex", "sessions", at.Format("2006/01/02"), "rollout-2026-01-01T00-00-00-"+id+ext)
		zsttest.WriteRollout(t, p, zsttest.SyntheticCodexRollout(id, workDir, at, "gpt-6-codex", 2, time.Minute), compressed, now)
		return home, workDir
	}

	readLocal := func() int {
		_, read, err := node.PrepareLocalUsage(nil)
		if err != nil {
			t.Fatal(err)
		}
		recs, err := read(context.Background(), since, before)
		if err != nil {
			t.Fatal(err)
		}
		return len(recs)
	}

	setupHome(false)
	plainCount := readLocal()
	home, workDir := setupHome(true)
	zstCount := readLocal()
	if plainCount != 2 || zstCount != plainCount {
		t.Fatalf("PrepareLocalUsage plain=%d zst=%d, want 2", plainCount, zstCount)
	}

	// Replace with a decompression bomb exceeding the test cap: PrepareLocalUsage must reject the truncated stream.
	t.Cleanup(usagezst.SetLimitsForTest(32<<10, 2, 0))
	bombPath := filepath.Join(home, ".codex", "sessions", at.Format("2006/01/02"), "rollout-2026-01-01T00-00-00-"+id+".jsonl.zst")
	zsttest.WriteRollout(t, bombPath, zsttest.BombRollout(id, workDir, at, 256<<10), true, now.Add(time.Second))
	if got := readLocal(); got != 0 {
		t.Fatalf("PrepareLocalUsage on capped bomb returned %d records, want 0", got)
	}
}
