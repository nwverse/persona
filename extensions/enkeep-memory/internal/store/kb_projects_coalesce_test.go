package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func kbTestCache(tag string) *KBProjectsCache {
	return &KBProjectsCache{
		FullReconciledAt: "2026-12-25T01:00:00Z",
		Entries: []KBProjectCacheEntry{
			{ID: "proj-1", Name: "Synthetic " + tag, ListUpdatedAt: "2026-12-25T01:00:00Z", FetchedAt: "2026-12-25T01:00:01Z"},
		},
	}
}

func kbLedgerPath(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, LedgerKBProjectsFile)
}

// TestKBProjectsNoChangeShortCircuits verifies identical
// content performs exactly one atomic replacement; later no-change calls do
// not write again.
func TestKBProjectsNoChangeShortCircuits(t *testing.T) {
	dir := buildLazyTestSplitStore(t, nil)
	st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cache := kbTestCache("first")
	changed, err := st.UpdateKBProjectsFile(nil, cache)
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

	changed, err = st.UpdateKBProjectsFile(nil, cloneKBProjectsCache(cache))
	if err != nil || changed {
		t.Fatalf("identical update changed=%v err=%v", changed, err)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("writes after identical update = %d, want 1", got)
	}
	info2, _ := os.Stat(kbLedgerPath(t, dir))
	if info2.ModTime() != info1.ModTime() {
		t.Fatal("ledger rewritten despite identical content")
	}
}

// TestKBProjectsCoalescesBurstAndFlushesOnClose verifies
// multiple changes inside the bounded window collapse to one replacement, and
// Close persists the latest payload.
func TestKBProjectsCoalescesBurstAndFlushesOnClose(t *testing.T) {
	dir := buildLazyTestSplitStore(t, nil)
	st, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	st.EnableKBProjectsCoalescing(120 * time.Millisecond)

	for i := 0; i < 5; i++ {
		if _, err := st.UpdateKBProjectsFile(nil, kbTestCache("burst-"+itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	// No immediate replacement while the window is open.
	if got := st.KBProjectsWriteCount(); got != 0 {
		t.Fatalf("coalesced burst wrote %d times before window", got)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st.KBProjectsWriteCount() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := st.KBProjectsWriteCount(); got != 1 {
		t.Fatalf("expected exactly one coalesced write, got %d", got)
	}
	f, err := LoadKBProjectsFile(dir)
	if err != nil || f.Cache == nil || len(f.Cache.Entries) != 1 || f.Cache.Entries[0].Name != "Synthetic burst-4" {
		t.Fatalf("coalesced latest payload wrong: %+v err=%v", f.Cache, err)
	}

	// A later change followed by Close must flush without waiting for the window.
	if _, err := st.UpdateKBProjectsFile(nil, kbTestCache("closing")); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	got := st.KBProjectsWriteCount()
	if got != 2 {
		t.Fatalf("Close flush produced writes=%d, want 2", got)
	}
	f, err = LoadKBProjectsFile(dir)
	if err != nil || f.Cache == nil || f.Cache.Entries[0].Name != "Synthetic closing" {
		t.Fatalf("Close did not persist latest payload: %+v err=%v", f.Cache, err)
	}
}

// TestKBProjectsRebuildAfterMissingOrTruncatedFile verifies
// a missing or truncated ledger loads as empty and is rebuilt consistently
// from authoritative project data without error.
func TestKBProjectsRebuildAfterMissingOrTruncatedFile(t *testing.T) {
	dir := t.TempDir()
	projects := []entry.KBProject{{ID: "proj-1", Name: "Recovered One"}, {ID: "proj-2", Name: "Recovered Two"}}

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RebuildKBProjectsFile(projects, kbTestCache("rebuild")); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate a crashed/lost ledger on restart.
	path := kbLedgerPath(t, dir)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadKBProjectsFile(dir)
	if err != nil {
		t.Fatalf("missing file must load as empty, got %v", err)
	}
	if len(loaded.Projects) != 0 {
		t.Fatalf("expected empty projects for missing file, got %d", len(loaded.Projects))
	}
	changed, err := reopened.RebuildKBProjectsFile(projects, kbTestCache("rebuild2"))
	if err != nil || !changed {
		t.Fatalf("rebuild after missing changed=%v err=%v", changed, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	// Truncate and reopen again: tolerant load plus rebuild.
	if err := os.WriteFile(path, []byte(`{"projects":[{"id":"broke`), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened2, err := Open(dir)
	if err != nil {
		t.Fatalf("open after truncated ledger: %v", err)
	}
	defer reopened2.Close()
	loaded, err = LoadKBProjectsFile(dir)
	if err != nil {
		t.Fatalf("truncated file must self-heal to empty, got %v", err)
	}
	if loaded == nil || len(loaded.Projects) != 0 {
		t.Fatalf("truncated load not empty: %+v", loaded)
	}
	if _, err := reopened2.RebuildKBProjectsFile(projects, nil); err != nil {
		t.Fatalf("rebuild after truncation: %v", err)
	}
	final, err := LoadKBProjectsFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(final.Projects) != 2 || final.Projects[1].Name != "Recovered Two" {
		t.Fatalf("rebuilt projects mismatch: %+v", final.Projects)
	}
}
