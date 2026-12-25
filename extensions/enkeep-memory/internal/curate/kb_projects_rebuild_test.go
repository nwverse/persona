package curate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestRebuildKBProjectsAfterLedgerLoss exercises through the
// knowledge-base source: a missing or truncated ledger after restart is
// rebuilt into a consistent project index with no error.
func TestRebuildKBProjectsAfterLedgerLoss(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := newKBCacheTestSource(12)
	c := newKBCacheTestCurator(t, st, src)
	ctx := context.Background()

	projects, err := c.RebuildKBProjects(ctx)
	if err != nil || len(projects) != 12 {
		t.Fatalf("initial rebuild projects=%d err=%v", len(projects), err)
	}
	if _, err := os.Stat(filepath.Join(dir, store.LedgerKBProjectsFile)); err != nil {
		t.Fatalf("ledger missing after rebuild: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Missing file on restart.
	path := filepath.Join(dir, store.LedgerKBProjectsFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	c2 := newKBCacheTestCurator(t, st2, newKBCacheTestSource(12))
	projects2, err := c2.RebuildKBProjects(ctx)
	if err != nil || len(projects2) != 12 {
		t.Fatalf("rebuild after loss projects=%d err=%v", len(projects2), err)
	}
	loaded, err := store.LoadKBProjectsFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Projects) != 12 || loaded.Cache == nil || len(loaded.Cache.Entries) != 12 {
		t.Fatalf("rebuilt ledger incomplete: projects=%d cache=%v", len(loaded.Projects), loaded.Cache != nil)
	}

	// Truncated file on a second restart self-heals.
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"projects":[{"id":"x`), 0o600); err != nil {
		t.Fatal(err)
	}
	st3, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	c3 := newKBCacheTestCurator(t, st3, newKBCacheTestSource(12))
	if _, err := c3.RebuildKBProjects(ctx); err != nil {
		t.Fatalf("rebuild after truncation: %v", err)
	}
	loaded, err = store.LoadKBProjectsFile(dir)
	if err != nil || len(loaded.Projects) != 12 {
		t.Fatalf("truncated rebuild mismatch: projects=%d err=%v", len(loaded.Projects), err)
	}
}
