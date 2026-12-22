//go:build persona_core_only || persona_without_memory_markdown

package kbcli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
	_ "github.com/nwverse/persona/server/internal/modules/all/node"
)

func TestCoreOnlyMarkdownCommandReadsRetainedProjectRules(t *testing.T) {
	archive := t.TempDir()
	path := filepath.Join(archive, "projects", "example")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const text = "# Retained rule\n"
	if err := root.WriteFile("agent-notes.md", []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed the disk layout an earlier full build would have left behind.
	store := markdown.NewProject(root, 16<<10)
	if _, err := store.Import(t.Context(), kbdoc.MarkdownImport{Online: true}); err != nil {
		t.Fatal(err)
	}
	args := []string{"markdown", "--archive", archive, "--project", "example"}
	var stdout, stderr bytes.Buffer
	if code := Main(t.Context(), args, strings.NewReader(`{"op":"managed-snapshot"}`), &stdout, &stderr); code != exitOK {
		t.Fatalf("read without writer: exit %d: %s", code, &stderr)
	}
	if code := Main(t.Context(), args, strings.NewReader(`{"op":"managed-commit","expected_revision":1,"writer":"builtin_markdown","name":"agent-notes.md","content":"replace"}`), &stdout, &stderr); code != exitUnavailable {
		t.Fatalf("write without writer: exit %d: %s", code, &stderr)
	}
	if note, err := kb.ReadAgentNote(archive, "projects/example/agent-notes.md"); note != text || err != nil {
		t.Fatalf("retained note = %q, %v", note, err)
	}
}
