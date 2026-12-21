package kbdoc

import (
	"strings"
	"testing"
)

func TestMarkdownValidationPreservesHashAndFrontmatterShape(t *testing.T) {
	content := []byte("---\nname: release\n---\nKeep the original wording.\n")
	f := MarkdownFile{Name: "projects/demo/agent-notes.md", Content: content, SHA256: MarkdownSHA256(content)}
	if err := ValidateMarkdownFile(f); err != nil {
		t.Fatalf("valid Markdown file rejected: %v", err)
	}
	f.SHA256 = strings.Repeat("0", 64)
	if err := ValidateMarkdownFile(f); err == nil {
		t.Fatal("mismatched Markdown hash accepted")
	}
}

func TestMarkdownCommitValidationBoundsAndNames(t *testing.T) {
	base := MarkdownCommit{
		BaseRevision: 3,
		Writer:       MarkdownWriterBuiltin,
		Files:        []MarkdownFile{{Name: "MEMORY.md", Content: []byte("memory")}},
	}
	if err := ValidateMarkdownCommit(base); err != nil {
		t.Fatalf("valid commit rejected: %v", err)
	}
	for _, name := range []string{"../escape.md", "/absolute.md", "projects/../escape.md", "memory/no-extension"} {
		c := base
		c.Files = []MarkdownFile{{Name: name, Content: []byte("x")}}
		if err := ValidateMarkdownCommit(c); err == nil {
			t.Errorf("invalid name %q accepted", name)
		}
	}
	tooLarge := base
	tooLarge.Files = []MarkdownFile{{Name: "large.md", Content: make([]byte, MaxMarkdownFileBytes+1)}}
	if err := ValidateMarkdownCommit(tooLarge); err == nil {
		t.Fatal("oversized Markdown file accepted")
	}
}

func TestMarkdownHandoffValidationRequiresKnownTarget(t *testing.T) {
	if err := ValidateMarkdownHandoff(MarkdownHandoff{BaseRevision: 1, To: MarkdownWriterNone}); err != nil {
		t.Fatalf("read-only handoff rejected: %v", err)
	}
	if err := ValidateMarkdownHandoff(MarkdownHandoff{To: "other"}); err == nil {
		t.Fatal("unknown handoff target accepted")
	}
}
