package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func kbTestCache(tag, fullAt, fetchedAt string) *KBProjectsCache {
	return &KBProjectsCache{
		FullReconciledAt: fullAt,
		Entries: []KBProjectCacheEntry{
			{
				ID:            "proj-1",
				Name:          "Synthetic " + tag,
				Aliases:       []string{"syn-" + tag},
				Dirs:          []string{"/work/" + tag},
				ListUpdatedAt: "2026-12-25T01:00:00Z",
				FetchedAt:     fetchedAt,
			},
		},
	}
}

func kbLedgerPath(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, LedgerKBProjectsFile)
}

// TestKBProjectsTimestampOnlyRefreshShortCircuits verifies that changing only
// refresh timestamps (FullReconciledAt / FetchedAt) does not rewrite disk, while
// real business-field changes write immediately and obey txnActive.
func TestKBProjectsTimestampOnlyRefreshShortCircuits(t *testing.T) {
	dir := buildLazyTestSplitStore(t, nil)
	st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cache1 := kbTestCache("first", "2026-12-25T01:00:00.000000001Z", "2026-12-25T01:00:01.000000001Z")
	changed, err := st.UpdateKBProjectsFile(nil, cache1)
	if err != nil || !changed {
		t.Fatalf("first update changed=%v err=%v", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after first update = %d, want 1", got)
	}
	info1, err := os.Stat(kbLedgerPath(t, dir))
	if err != nil {
		t.Fatal(err)
	}

	// Only FullReconciledAt and FetchedAt change: must short-circuit with zero writes.
	cache2 := kbTestCache("first", "2026-12-25T02:00:00.999999999Z", "2026-12-25T02:00:01.999999999Z")
	changed, err = st.UpdateKBProjectsFile(nil, cache2)
	if err != nil || changed {
		t.Fatalf("timestamp-only update changed=%v err=%v, want false, nil", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after timestamp-only update = %d, want 1", got)
	}
	info2, _ := os.Stat(kbLedgerPath(t, dir))
	if info2.ModTime() != info1.ModTime() {
		t.Fatal("ledger rewritten despite timestamp-only change")
	}
	// On-disk timestamps must not have advanced either.
	loaded, err := LoadKBProjectsFile(dir)
	if err != nil || loaded.Cache == nil || loaded.Cache.FullReconciledAt != cache1.FullReconciledAt {
		t.Fatalf("on-disk timestamp drifted: %+v err=%v", loaded, err)
	}

	// Changing a real business field writes immediately outside a transaction.
	cache3 := kbTestCache("renamed", "2026-12-25T03:00:00Z", "2026-12-25T03:00:01Z")
	changed, err = st.UpdateKBProjectsFile(nil, cache3)
	if err != nil || !changed {
		t.Fatalf("business change update changed=%v err=%v", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 2 {
		t.Fatalf("writes after business change = %d, want 2", got)
	}

	// Active transaction must reject out-of-band cache writes with ErrTxnActive.
	st.Lock()
	st.BeginTxn()
	st.Unlock()
	if _, err := st.UpdateKBProjectsFile(nil, kbTestCache("during-txn", "2026-12-25T04:00:00Z", "2026-12-25T04:00:01Z")); !errors.Is(err, ErrTxnActive) {
		t.Fatalf("update during txn err=%v, want ErrTxnActive", err)
	}
	if got := st.KBProjectsWriteCount(); got != 2 {
		t.Fatalf("txnActive write leaked to disk: writes=%d", got)
	}
	st.Lock()
	st.AbortTxn()
	st.Unlock()
}

// TestKBProjectsRebuildFileIdempotentWithTrailingNewline verifies RebuildKBProjectsFile
// trims trailing newlines on both sides and performs no write when content is unchanged.
func TestKBProjectsRebuildFileIdempotentWithTrailingNewline(t *testing.T) {
	dir := buildLazyTestSplitStore(t, nil)
	st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	projects := []entry.KBProject{{ID: "proj-1", Name: "Alpha"}, {ID: "proj-2", Name: "Beta"}}
	cache := kbTestCache("alpha", "2026-12-25T01:00:00Z", "2026-12-25T01:00:01Z")

	changed, err := st.RebuildKBProjectsFile(projects, cache)
	if err != nil || !changed {
		t.Fatalf("first rebuild changed=%v err=%v", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after first rebuild = %d, want 1", got)
	}

	// Repeating with identical content must short-circuit even though encoded JSON ends with '\n'.
	changed, err = st.RebuildKBProjectsFile(projects, cloneKBProjectsCache(cache))
	if err != nil || changed {
		t.Fatalf("idempotent rebuild changed=%v err=%v, want false, nil", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after idempotent rebuild = %d, want 1", got)
	}

	// Repeating with timestamp-only cache changes must also short-circuit.
	changed, err = st.RebuildKBProjectsFile(projects, kbTestCache("alpha", "2026-12-25T09:00:00Z", "2026-12-25T09:00:01Z"))
	if err != nil || changed {
		t.Fatalf("timestamp-only rebuild changed=%v err=%v, want false, nil", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after timestamp-only rebuild = %d, want 1", got)
	}
}

// TestSplitStoreKBProjectsMissingOrCorruptDegradesAndRebuilds exercises a real
// split store when ledger/kb-projects.json is deleted or truncated before restart.
func TestSplitStoreKBProjectsMissingOrCorruptDegradesAndRebuilds(t *testing.T) {
	dir := buildLazyTestSplitStore(t, nil)
	projects := []entry.KBProject{{ID: "proj-1", Name: "Recovered One"}, {ID: "proj-2", Name: "Recovered Two"}}

	st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RebuildKBProjectsFile(projects, kbTestCache("rebuild", "2026-12-25T01:00:00Z", "2026-12-25T01:00:01Z")); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Case 1: missing ledger/kb-projects.json must not block split-store startup.
	path := kbLedgerPath(t, dir)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("split OpenWithOptions failed on missing kb-projects.json: %v", err)
	}
	if !reopened.KBProjectsNeedsRebuild() {
		t.Fatal("expected KBProjectsNeedsRebuild() == true after missing file startup")
	}
	if len(reopened.S.Exits.Projects) != 0 {
		t.Fatalf("expected degraded empty projects, got %+v", reopened.S.Exits.Projects)
	}
	changed, err := reopened.RebuildKBProjectsFile(projects, kbTestCache("rebuild2", "2026-12-25T02:00:00Z", "2026-12-25T02:00:01Z"))
	if err != nil || !changed {
		t.Fatalf("rebuild after missing changed=%v err=%v", changed, err)
	}
	if reopened.KBProjectsNeedsRebuild() {
		t.Fatal("KBProjectsNeedsRebuild() should clear after successful rebuild")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	// Case 2: truncated/corrupt ledger/kb-projects.json must degrade to empty and rebuild cleanly.
	if err := os.WriteFile(path, []byte(`{"projects":[{"id":"broke`), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened2, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("split OpenWithOptions failed on corrupt kb-projects.json: %v", err)
	}
	defer reopened2.Close()
	if !reopened2.KBProjectsNeedsRebuild() {
		t.Fatal("expected KBProjectsNeedsRebuild() == true after corrupt file startup")
	}
	if len(reopened2.S.Exits.Projects) != 0 {
		t.Fatalf("expected degraded empty projects on corrupt file, got %+v", reopened2.S.Exits.Projects)
	}
	if _, err := reopened2.RebuildKBProjectsFile(projects, kbTestCache("rebuild3", "2026-12-25T03:00:00Z", "2026-12-25T03:00:01Z")); err != nil {
		t.Fatalf("rebuild after corruption: %v", err)
	}
	if reopened2.KBProjectsNeedsRebuild() {
		t.Fatal("KBProjectsNeedsRebuild() should clear after corrupt rebuild")
	}

	// Reopening after rebuild loads the authoritative projects and updated manifest cleanly.
	reopened3, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("reopen after rebuild: %v", err)
	}
	defer reopened3.Close()
	if reopened3.KBProjectsNeedsRebuild() {
		t.Fatal("clean reopen should not request rebuild")
	}
	if len(reopened3.S.Exits.Projects) != 2 || reopened3.S.Exits.Projects[1].Name != "Recovered Two" {
		t.Fatalf("reopened projects mismatch: %+v", reopened3.S.Exits.Projects)
	}
}
