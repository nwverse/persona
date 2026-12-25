package curate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildSplitStoreForKBTest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		_ = st.Close()
		t.Fatalf("st.Save: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		_ = st.Close()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("st.Close: %v", err)
	}
	return dir
}

// TestSplitStoreFirstRefreshSelfHealsKBProjectsLedger verifies on a real split
// store that a missing or truncated ledger/kb-projects.json degrades to empty
// without blocking startup, is automatically rebuilt on the first production
// RefreshKBProjects call, and subsequent unchanged refreshes perform zero writes.
func TestSplitStoreFirstRefreshSelfHealsKBProjectsLedger(t *testing.T) {
	dir := buildSplitStoreForKBTest(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)

	openCurator := func(st *store.Store, src *kbCacheTestSource) *Curator {
		c := newKBCacheTestCurator(t, st, src)
		c.Now = func() time.Time { return now }
		return c
	}

	st1, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("initial split open: %v", err)
	}
	c1 := openCurator(st1, newKBCacheTestSource(12))
	projects, err := c1.RebuildKBProjects(ctx)
	if err != nil || len(projects) != 12 {
		t.Fatalf("initial rebuild projects=%d err=%v", len(projects), err)
	}
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}

	// Case 1: delete ledger/kb-projects.json before restart; first RefreshKBProjects must rebuild it.
	path := filepath.Join(dir, store.LedgerKBProjectsFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	st2, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("split open with missing kb-projects.json: %v", err)
	}
	if !st2.KBProjectsNeedsRebuild() {
		t.Fatal("expected KBProjectsNeedsRebuild() == true after missing file")
	}
	c2 := openCurator(st2, newKBCacheTestSource(12))
	projects2, err := c2.RefreshKBProjects(ctx)
	if err != nil || len(projects2) != 12 {
		t.Fatalf("first RefreshKBProjects after loss: projects=%d err=%v", len(projects2), err)
	}
	if st2.KBProjectsNeedsRebuild() {
		t.Fatal("KBProjectsNeedsRebuild() still true after first RefreshKBProjects")
	}
	loaded, err := store.LoadKBProjectsFile(dir)
	if err != nil || len(loaded.Projects) != 12 || loaded.Cache == nil || len(loaded.Cache.Entries) != 12 {
		t.Fatalf("self-healed ledger incomplete: projects=%d cache=%v err=%v", len(loaded.Projects), loaded.Cache != nil, err)
	}

	// Subsequent refresh with a newer wall clock but unchanged business metadata must not write disk.
	writesAfterHeal := st2.KBProjectsWriteCount()
	now = now.Add(5 * time.Minute)
	if _, err := c2.RefreshKBProjects(ctx); err != nil {
		t.Fatalf("second RefreshKBProjects: %v", err)
	}
	if got := st2.KBProjectsWriteCount(); got != writesAfterHeal {
		t.Fatalf("timestamp-only RefreshKBProjects rewrote disk: writes %d -> %d", writesAfterHeal, got)
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}

	// Case 2: truncate ledger/kb-projects.json before restart; first RefreshKBProjects self-heals again.
	if err := os.WriteFile(path, []byte(`{"projects":[{"id":"x`), 0o600); err != nil {
		t.Fatal(err)
	}
	st3, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("split open with truncated kb-projects.json: %v", err)
	}
	defer st3.Close()
	if !st3.KBProjectsNeedsRebuild() {
		t.Fatal("expected KBProjectsNeedsRebuild() == true after truncated file")
	}
	c3 := openCurator(st3, newKBCacheTestSource(12))
	now = now.Add(5 * time.Minute)
	if _, err := c3.RefreshKBProjects(ctx); err != nil {
		t.Fatalf("first RefreshKBProjects after truncation: %v", err)
	}
	if st3.KBProjectsNeedsRebuild() {
		t.Fatal("KBProjectsNeedsRebuild() still true after truncation recovery")
	}
	loaded, err = store.LoadKBProjectsFile(dir)
	if err != nil || len(loaded.Projects) != 12 {
		t.Fatalf("truncated recovery mismatch: projects=%d err=%v", len(loaded.Projects), err)
	}
}
