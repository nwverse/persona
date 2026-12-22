package markdown

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

func TestMarkdownAdapterImportsLegacyFilesAndPublishesReadOnlyProjection(t *testing.T) {
	root := t.TempDir()
	legacy := "---\nname: tea\ndescription: keep this frontmatter\n---\nPrefer tea.\n"
	writeMarkdownTestFile(t, filepath.Join(root, "memory", "tea.md"), legacy, 0o600)
	writeMarkdownTestFile(t, filepath.Join(root, "MEMORY.md"), "- [Tea](memory/tea.md)\n", 0o600)
	writeMarkdownTestFile(t, filepath.Join(root, "projects", "demo", "agent-notes.md"), "# Agent rule\nKeep the source.\n", 0o600)

	store := NewMarkdownAdapter(root)
	before, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if before.Mode != kbdoc.MarkdownLegacy || len(before.Files) != 3 {
		t.Fatalf("legacy snapshot = %+v", before)
	}

	receipt, err := store.Import(context.Background(), kbdoc.MarkdownImport{BaseRevision: before.Revision, Online: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !receipt.Imported || receipt.Mode != kbdoc.MarkdownManaged || receipt.Writer != kbdoc.MarkdownWriterBuiltin || receipt.Revision != 1 {
		t.Fatalf("import receipt = %+v", receipt)
	}
	for _, name := range []string{"memory/tea.md", "MEMORY.md", "projects/demo/agent-notes.md"} {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o222 != 0 {
			t.Fatalf("projection %s is writable: %o", name, info.Mode().Perm())
		}
	}
	got, err := store.Read(context.Background(), "memory/tea.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Content) != legacy || got.SHA256 != kbdoc.MarkdownSHA256([]byte(legacy)) {
		t.Fatalf("managed file changed: %+v", got)
	}

	updated := "---\nname: tea\ndescription: keep this frontmatter\n---\nPrefer coffee.\n"
	committed, err := store.Commit(context.Background(), kbdoc.MarkdownCommit{
		BaseRevision: receipt.Revision,
		Writer:       kbdoc.MarkdownWriterBuiltin,
		Files:        []kbdoc.MarkdownFile{{Name: "memory/tea.md", Content: []byte(updated)}},
	})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if committed.Revision != receipt.Revision+1 {
		t.Fatalf("commit revision = %d, want %d", committed.Revision, receipt.Revision+1)
	}
	if got := readMarkdownTestFile(t, filepath.Join(root, "memory", "tea.md")); got != updated {
		t.Fatalf("projection = %q, want %q", got, updated)
	}
}

func TestMarkdownAdapterDetectsExternalEditAndRejectsStaleWriter(t *testing.T) {
	root := t.TempDir()
	writeMarkdownTestFile(t, filepath.Join(root, "MEMORY.md"), "original\n", 0o600)
	store := NewMarkdownStore(root)
	initial, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	imported, err := store.Import(context.Background(), kbdoc.MarkdownImport{BaseRevision: initial.Revision, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "MEMORY.md")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	writeMarkdownTestFile(t, path, "owner edit\n", 0o600)

	snapshot, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.ExternalEdits) != 1 || string(snapshot.ExternalEdits[0].Content) != "owner edit\n" {
		t.Fatalf("external edits = %+v", snapshot.ExternalEdits)
	}
	_, err = store.Commit(context.Background(), kbdoc.MarkdownCommit{
		BaseRevision: imported.Revision,
		Writer:       kbdoc.MarkdownWriterBuiltin,
		Files:        []kbdoc.MarkdownFile{{Name: "MEMORY.md", Content: []byte("engine edit\n")}},
	})
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("Commit external edit error = %v, want conflict", err)
	}
	if got := readMarkdownTestFile(t, path); got != "owner edit\n" {
		t.Fatalf("owner edit was overwritten: %q", got)
	}
	_, err = store.Commit(context.Background(), kbdoc.MarkdownCommit{
		BaseRevision: imported.Revision - 1,
		Writer:       kbdoc.MarkdownWriterBuiltin,
		Files:        []kbdoc.MarkdownFile{{Name: "MEMORY.md", Content: []byte("stale\n")}},
	})
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("stale commit error = %v, want conflict", err)
	}
}

func TestMarkdownAdapterOfflinePendingDisableAndRollback(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "MEMORY.md")
	writeMarkdownTestFile(t, path, "before\n", 0o600)
	store := NewMarkdownAdapter(root)

	pending, err := store.Import(context.Background(), kbdoc.MarkdownImport{Online: false})
	if err != nil {
		t.Fatal(err)
	}
	if !pending.Pending || pending.Mode != kbdoc.MarkdownPending {
		t.Fatalf("pending receipt = %+v", pending)
	}
	if got := readMarkdownTestFile(t, path); got != "before\n" {
		t.Fatalf("offline import changed source: %q", got)
	}

	managed, err := store.Import(context.Background(), kbdoc.MarkdownImport{BaseRevision: pending.Revision, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := store.Disable(context.Background(), managed.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Mode != kbdoc.MarkdownReadOnly || disabled.Writer != kbdoc.MarkdownWriterNone {
		t.Fatalf("disable receipt = %+v", disabled)
	}
	if _, err := store.Commit(context.Background(), kbdoc.MarkdownCommit{BaseRevision: disabled.Revision, Writer: kbdoc.MarkdownWriterBuiltin}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("commit while disabled error = %v, want conflict", err)
	}
	rolled, err := store.Rollback(context.Background(), disabled.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if rolled.Mode != kbdoc.MarkdownLegacy || rolled.Writer != kbdoc.MarkdownWriterLegacy {
		t.Fatalf("rollback receipt = %+v", rolled)
	}
	if got := readMarkdownTestFile(t, path); got != "before\n" {
		t.Fatalf("rollback projection = %q", got)
	}
	after, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode != kbdoc.MarkdownLegacy || after.Writer != kbdoc.MarkdownWriterLegacy || after.Revision != rolled.Revision {
		t.Fatalf("after rollback snapshot = %+v", after)
	}
}

func TestMarkdownAdapterConcurrentCommitsHaveOneCASWinner(t *testing.T) {
	root := t.TempDir()
	writeMarkdownTestFile(t, filepath.Join(root, "MEMORY.md"), "base\n", 0o600)
	first := NewMarkdownAdapter(root)
	initial, err := first.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	imported, err := first.Import(context.Background(), kbdoc.MarkdownImport{BaseRevision: initial.Revision, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	stores := []*MarkdownAdapter{NewMarkdownAdapter(root), NewMarkdownAdapter(root)}
	contents := []string{"writer-a\n", "writer-b\n"}
	results := make(chan error, len(stores))
	var wg sync.WaitGroup
	for i, store := range stores {
		wg.Add(1)
		go func(i int, store *MarkdownAdapter) {
			defer wg.Done()
			_, commitErr := store.Commit(context.Background(), kbdoc.MarkdownCommit{
				BaseRevision: imported.Revision,
				Writer:       kbdoc.MarkdownWriterBuiltin,
				Files:        []kbdoc.MarkdownFile{{Name: "MEMORY.md", Content: []byte(contents[i])}},
			})
			results <- commitErr
		}(i, store)
	}
	wg.Wait()
	close(results)
	winners := 0
	conflicts := 0
	for err := range results {
		if err == nil {
			winners++
		} else if kbdoc.ErrorCodeOf(err) == kbdoc.CodeConflict {
			conflicts++
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("concurrent commit outcomes winners=%d conflicts=%d", winners, conflicts)
	}
}

func TestMarkdownAdapterWriterHandoffLeavesProjectionReadable(t *testing.T) {
	root := t.TempDir()
	writeMarkdownTestFile(t, filepath.Join(root, "MEMORY.md"), "handoff\n", 0o600)
	store := NewMarkdownAdapter(root)
	initial, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	managed, err := store.Import(context.Background(), kbdoc.MarkdownImport{BaseRevision: initial.Revision, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	readOnly, err := store.Handoff(context.Background(), kbdoc.MarkdownHandoff{
		BaseRevision: managed.Revision,
		From:         kbdoc.MarkdownWriterBuiltin,
		To:           kbdoc.MarkdownWriterNone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if readOnly.Mode != kbdoc.MarkdownReadOnly || readOnly.Writer != kbdoc.MarkdownWriterNone {
		t.Fatalf("read-only handoff = %+v", readOnly)
	}
	if got := readMarkdownTestFile(t, filepath.Join(root, "MEMORY.md")); got != "handoff\n" {
		t.Fatalf("projection after handoff = %q", got)
	}
	if _, err := store.Commit(context.Background(), kbdoc.MarkdownCommit{
		BaseRevision: readOnly.Revision,
		Writer:       kbdoc.MarkdownWriterBuiltin,
		Files:        []kbdoc.MarkdownFile{{Name: "MEMORY.md", Content: []byte("must fail\n")}},
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("commit with no writer error = %v, want conflict", err)
	}
	if _, err := store.Handoff(context.Background(), kbdoc.MarkdownHandoff{
		BaseRevision: managed.Revision,
		From:         kbdoc.MarkdownWriterBuiltin,
		To:           kbdoc.MarkdownWriterNone,
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("stale handoff error = %v, want conflict", err)
	}
}

func TestMarkdownAdapterImportIsIdempotent(t *testing.T) {
	root := t.TempDir()
	writeMarkdownTestFile(t, filepath.Join(root, "MEMORY.md"), "once\n", 0o600)
	store := NewMarkdownAdapter(root)
	initial, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Import(context.Background(), kbdoc.MarkdownImport{BaseRevision: initial.Revision, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Import(context.Background(), kbdoc.MarkdownImport{BaseRevision: first.Revision, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	if second.Revision != first.Revision || second.Imported || second.Changed {
		t.Fatalf("second import changed managed revision: first=%+v second=%+v", first, second)
	}
}

func writeMarkdownTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readMarkdownTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
