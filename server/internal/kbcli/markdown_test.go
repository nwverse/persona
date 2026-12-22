//go:build !persona_without_memory_markdown && !persona_core_only

package kbcli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
	_ "github.com/nwverse/persona/server/internal/modules/all/node"
)

func TestMarkdownCommandMigratesPublishedProjectRules(t *testing.T) {
	archive := t.TempDir()
	root := filepath.Join(archive, "projects", "example")
	const source = "---\nagent_notes:\n  always: true\n---\n# Use the shared fixture\n"
	for name, body := range map[string]string{
		"agent-notes.md": source, "MEMORY.md": "# Memory index\n", "memory/fact.md": "# Old fact\n", "summary.md": "# Project summary\n",
	} {
		writeMarkdownFixture(t, filepath.Join(root, filepath.FromSlash(name)), body)
	}
	args := []string{"markdown", "--archive", archive, "--project", "example"}
	var receipt kbdoc.MarkdownReceipt
	runMarkdownFixture(t, args, markdown.Request{Op: "managed-import", Online: true}, &receipt)
	if receipt.Mode != kbdoc.MarkdownManaged || len(receipt.Files) != 3 {
		t.Fatalf("project import = %+v", receipt)
	}
	for _, file := range receipt.Files {
		path := filepath.Join(root, filepath.FromSlash(file.Name))
		if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o222 != 0 {
			t.Fatalf("project projection mode for %s: %v, %v", file.Name, info, err)
		}
	}
	if info, err := os.Stat(filepath.Join(root, "summary.md")); err != nil || info.Mode().Perm()&0o222 == 0 {
		t.Fatalf("unrelated project summary changed: %v, %v", info, err)
	}
	if _, err := kb.RunProjectMarkdownMemory(t.Context(), archive, kb.KindProject, "example", markdown.Request{
		Op: "managed-commit", ExpectedRevision: receipt.Revision, Writer: string(kbdoc.MarkdownWriterBuiltin),
		Name: "agent-notes.md", Content: strings.Repeat("a", 16<<10+1),
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("oversized published note write = %v", err)
	}
	const updated = "---\nagent_notes:\n  always: true\n---\n# New shared rule\n"
	runMarkdownFixture(t, args, markdown.Request{Op: "managed-commit", ExpectedRevision: receipt.Revision,
		Writer: string(kbdoc.MarkdownWriterBuiltin), Name: "agent-notes.md", Content: updated}, &receipt)
	runMarkdownFixture(t, args, markdown.Request{Op: "managed-disable", ExpectedRevision: receipt.Revision}, &receipt)
	if note, err := kb.ReadAgentNote(archive, "projects/example/agent-notes.md"); note != updated || err != nil {
		t.Fatalf("disabled publication read = %q, %v", note, err)
	}
	if notes, err := kb.PublishedAgentNotes(t.Context(), archive, kb.KindProject, "example"); len(notes) != 1 || err != nil {
		t.Fatalf("disabled published assets = %v, %v", notes, err)
	}
	runMarkdownFixture(t, args, markdown.Request{Op: "managed-rollback", ExpectedRevision: receipt.Revision}, &receipt)
	if note, err := kb.ReadAgentNote(archive, "projects/example/agent-notes.md"); note != source || err != nil {
		t.Fatalf("rolled-back publication = %q, %v", note, err)
	}
}

func TestMarkdownCommandQueuesOfflineNodeAndResumes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "memory")
	path := filepath.Join(root, "MEMORY.md")
	writeMarkdownFixture(t, path, "offline\n")
	args := []string{"markdown", "--node-memory-dir", root}
	var pending kbdoc.MarkdownReceipt
	runMarkdownFixture(t, args, markdown.Request{Op: "managed-import"}, &pending)
	if pending.Mode != kbdoc.MarkdownPending || pending.Writer != kbdoc.MarkdownWriterLegacy {
		t.Fatalf("offline import = %+v", pending)
	}
	writeMarkdownFixture(t, path, "legacy writer while offline\n")
	var imported kbdoc.MarkdownReceipt
	runMarkdownFixture(t, args, markdown.Request{Op: "managed-import", ExpectedRevision: pending.Revision, Online: true}, &imported)
	if imported.Revision <= pending.Revision || len(imported.Files) != 1 || string(imported.Files[0].Content) != "legacy writer while offline\n" {
		t.Fatalf("resumed import = %+v", imported)
	}
}

func runMarkdownFixture(t *testing.T, args []string, request markdown.Request, out any) {
	t.Helper()
	input, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := Main(t.Context(), args, bytes.NewReader(input), &stdout, &stderr); code != exitOK {
		t.Fatalf("markdown %s: exit %d: %s", request.Op, code, &stderr)
	}
	if err := json.Unmarshal(stdout.Bytes(), out); err != nil {
		t.Fatal(err)
	}
}

func writeMarkdownFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
