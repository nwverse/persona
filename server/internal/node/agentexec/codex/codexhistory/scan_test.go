package codexhistory

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testScanWindow = 14 * 24 * time.Hour

// Migrated from node/codex_rollout_refresh_test.go (Refs #41307, W13-5D).
// The live scan reads through the shared metadata cache and prunes it at the
// older relist.
func TestRolloutScanPrunesDeletedMeta(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex")
	now := time.Now()
	const (
		kept = "a1111111-1111-1111-1111-111111111111"
		gone = "a2222222-2222-2222-2222-222222222222"
	)
	writeMetaRollout(t, home, kept, "/w", now, now)
	gonePath := writeMetaRollout(t, home, gone, "/w", now, now)

	scanner := NewRolloutScanner(nil)
	scan := func() ScanIndex {
		return scanner.Scan(
			codex, now, testScanWindow, time.Minute, metaTestSettle,
			RecentRolloutDirs(codex, now, testScanWindow),
			filepath.Glob, filepath.Glob, rolloutID, nil, nil, nil,
		)
	}
	scanner.ExpireOlder()
	if got := scan().Rollouts; len(got) != 2 {
		t.Fatalf("rollouts before deletion: %d, want 2", len(got))
	}
	if n := scanner.Metas().MetaCount(); n != 2 {
		t.Fatalf("metas before deletion: %d, want 2", n)
	}
	if err := os.Remove(gonePath); err != nil {
		t.Fatal(err)
	}
	scanner.ExpireOlder()
	if got := scan().Rollouts; len(got) != 1 || got[0].ID != kept {
		t.Fatalf("rollouts after deletion: %+v", got)
	}
	if n := scanner.Metas().MetaCount(); n != 1 {
		t.Fatalf("metas after deletion: %d, want 1", n)
	}
}
