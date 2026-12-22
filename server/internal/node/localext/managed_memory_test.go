//go:build !persona_without_memory_markdown && !persona_core_only

package localext

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/assistantwire"
	_ "github.com/nwverse/persona/server/internal/modules/all/node"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestManagedMemoryOpImportsCommitsAndRollsBack(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "MEMORY.md")
	if err := os.WriteFile(path, []byte("before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := managedMemoryOpResult(t, root, MemoryOp{Op: "managed-snapshot"}).(kbdoc.MarkdownSnapshot)
	imported := managedMemoryOpResult(t, root, MemoryOp{Op: "managed-import", ExpectedRevision: snapshot.Revision, Online: true}).(kbdoc.MarkdownReceipt)
	if imported.Mode != kbdoc.MarkdownManaged || !ManagedMemoryMode(root) {
		t.Fatalf("import result = %+v", imported)
	}
	committed := managedMemoryOpResult(t, root, MemoryOp{
		Op: "managed-commit", ExpectedRevision: imported.Revision, Writer: string(kbdoc.MarkdownWriterBuiltin),
		Name: "MEMORY.md", Content: "after\n",
	}).(kbdoc.MarkdownReceipt)
	if committed.Revision != imported.Revision+1 {
		t.Fatalf("commit result = %+v", committed)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "after\n" {
		t.Fatalf("projection = %q, %v", got, err)
	}
	rolled := managedMemoryOpResult(t, root, MemoryOp{Op: "managed-rollback", ExpectedRevision: committed.Revision}).(kbdoc.MarkdownReceipt)
	if rolled.Mode != kbdoc.MarkdownLegacy {
		t.Fatalf("rollback result = %+v", rolled)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "before\n" {
		t.Fatalf("rollback content = %q, %v", got, err)
	}
}

func TestManagedMemoryOpOfflineStateIsPending(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("offline\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := managedMemoryOpResult(t, root, MemoryOp{Op: "managed-snapshot"}).(kbdoc.MarkdownSnapshot)
	pending := managedMemoryOpResult(t, root, MemoryOp{Op: "managed-import", ExpectedRevision: snapshot.Revision}).(kbdoc.MarkdownReceipt)
	if pending.Mode != kbdoc.MarkdownPending || !pending.Pending || ManagedMemoryMode(root) {
		t.Fatalf("pending result = %+v", pending)
	}
	resume := MemoryOp{Op: "managed-import", ExpectedRevision: pending.Revision, Online: true}
	unlock, err := LockLegacyMemoryWrite(root, "write")
	if err != nil {
		t.Fatal(err)
	}
	_, err = ManagedMemoryOp(root, resume, moduleswitch.Set{})
	unlock()
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("import while legacy writer holds the lock = %v", err)
	}
	managedMemoryOpResult(t, root, resume)
	if release, err := LockLegacyMemoryWrite(root, "write"); err == nil {
		release()
		t.Fatal("legacy writer can still lock the managed collection")
	}
}

func TestManagedMemoryRecordProjectionRemainsReadOnly(t *testing.T) {
	root := t.TempDir()
	const name, contents = "tea.md", "Tea note\n"
	path := filepath.Join(root, name)
	for filename, text := range map[string]string{path: contents, filepath.Join(root, memoryIndexName): "- [Tea](tea.md)\n"} {
		if err := os.WriteFile(filename, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readCard := func(wantDelete bool) *assistantwire.MemoryCard {
		t.Helper()
		result, err := ListMemory(root, MemoryOp{Cards: true, RecordProjection: true}, ManagedMemoryMode(root))
		if err != nil {
			t.Fatal(err)
		}
		files := result["files"].([]MemoryFile)
		if result["supports_revision_delete"] != wantDelete || len(files) != 1 || files[0].Name != name || files[0].Card == nil {
			t.Fatalf("record projection = %+v", result)
		}
		return files[0].Card
	}
	legacy := readCard(true)
	if legacy.Revision == "" {
		t.Fatal("legacy card has no revision")
	}
	imported := managedMemoryOpResult(t, root, MemoryOp{Op: "managed-import", Online: true}).(kbdoc.MarkdownReceipt)
	managed := readCard(false)
	if managed.Revision != "" || managed.EditMetadata || managed.Body != legacy.Body {
		t.Fatalf("managed card = %+v", managed)
	}
	managedMemoryOpResult(t, root, MemoryOp{Op: "managed-rollback", ExpectedRevision: imported.Revision})
	readCard(true)
	purge := MemoryOp{Op: "delete", Name: name, PurgeID: "purge", PolicyEpoch: 1}
	if out, err := PurgeMemoryFile(purge, []string{root}, filepath.Join(root, "merges"), filepath.Join(root, "receipts")); !errors.Is(err, assistantwire.ErrPurgeReadback) || out != nil {
		t.Fatalf("purge receipt with retained recovery files = %v, %v", out, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != contents {
		t.Fatalf("purge changed the original path: %q, %v", got, err)
	}
}

func managedMemoryOpResult(t *testing.T, root string, op MemoryOp) any {
	t.Helper()
	result, err := ManagedMemoryOp(root, op, moduleswitch.Set{})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
