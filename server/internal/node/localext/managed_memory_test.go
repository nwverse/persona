package localext

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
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
	if pending.Mode != kbdoc.MarkdownPending || !pending.Pending {
		t.Fatalf("pending result = %+v", pending)
	}
}

func managedMemoryOpResult(t *testing.T, root string, op MemoryOp) any {
	t.Helper()
	result, err := ManagedMemoryOp(root, op)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
