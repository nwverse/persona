package kbtools

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
)

type semanticMemoryReader struct{}

func (semanticMemoryReader) PrimaryMemoryConfigured() bool { return true }
func (semanticMemoryReader) PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	return []extmgr.MemorySourceRead{{Extension: "hindsight-memory", Contribution: "memory", Dataset: "notes", SceneMatched: true,
		Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "semantic-1", Text: "Hindsight semantic result", SourceRef: "docs/semantic.json", Status: "active"},
			{ID: "semantic-doc", Text: "Hindsight semantic document result", SourceRef: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Status: "active"},
			{ID: "semantic-hex", Text: "Hindsight semantic digest result", SourceRef: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", Status: "active"},
			{ID: "semantic-legacy", Text: "Hindsight semantic legacy note result", SourceRef: "legacy-md:memory-notes.md", Status: "active"},
			{ID: "semantic-remember", Text: "Hindsight semantic remember result", SourceRef: "remember-remember-0123456789abcdef01234567", Status: "active"},
			{ID: "semantic-backfill", Text: "Hindsight semantic topic result", SourceRef: "kb-backfill:topics:memory-lab:c03", Status: "active"},
		}}}}}
}

func TestKBSearchIncludesPrimarySemanticResults(t *testing.T) {
	h := newHost(t)
	out, err := NewWithSync(h, semanticMemoryReader{}).Tool(context.Background(), "kb_search", []byte(`{"query":"semantic"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"semantic_results"`) || !strings.Contains(out, "Hindsight semantic result") {
		t.Fatalf("semantic result missing: %s", out)
	}
}

func TestKBSearchIncludesHindsightOpaqueSourceRefs(t *testing.T) {
	h := newHost(t)
	out, err := NewWithSync(h, semanticMemoryReader{}).Tool(context.Background(), "kb_search", []byte(`{"query":"semantic","limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Hindsight semantic document result",
		"Hindsight semantic digest result",
		"Hindsight semantic legacy note result",
		"Hindsight semantic remember result",
		"Hindsight semantic topic result",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("opaque SourceRef result %q missing: %s", want, out)
		}
	}
}

func TestKBSearchOpaqueSourceRefsKeepKindAndMessageFilters(t *testing.T) {
	h := newHost(t)
	out, err := NewWithSync(h, semanticMemoryReader{}).Tool(context.Background(), "kb_search", []byte(`{"query":"semantic","kind":"topics","messages":false,"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Hindsight semantic topic result") {
		t.Fatalf("topic opaque SourceRef missing: %s", out)
	}
	for _, unwanted := range []string{
		"Hindsight semantic document result",
		"Hindsight semantic digest result",
		"Hindsight semantic legacy note result",
		"Hindsight semantic remember result",
		"Hindsight semantic result",
	} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("opaque SourceRef filter leaked %q: %s", unwanted, out)
		}
	}

	docsOut, err := NewWithSync(h, semanticMemoryReader{}).Tool(context.Background(), "kb_search", []byte(`{"query":"semantic","kind":"docs","messages":false,"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(docsOut, "Hindsight semantic remember result") || !strings.Contains(docsOut, "Hindsight semantic result") {
		t.Fatalf("docs kind filter missed remember/doc results: %s", docsOut)
	}
	for _, unwanted := range []string{
		"Hindsight semantic document result",
		"Hindsight semantic digest result",
		"Hindsight semantic legacy note result",
		"Hindsight semantic topic result",
	} {
		if strings.Contains(docsOut, unwanted) {
			t.Fatalf("docs kind filter leaked %q: %s", unwanted, docsOut)
		}
	}
}

func TestHindsightSourceMatchesRejectsUnsafeOrUnscopedRefs(t *testing.T) {
	tests := []struct {
		name     string
		ref      string
		kind     string
		messages bool
		want     bool
	}{
		{name: "empty ref", ref: "", messages: true},
		{name: "document default", ref: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", messages: true, want: true},
		{name: "document kind is unknown", ref: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", kind: "topics", messages: true},
		{name: "document messages disabled", ref: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", messages: false},
		{name: "bare digest default", ref: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", messages: true, want: true},
		{name: "bare digest kind is unknown", ref: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", kind: "docs", messages: true},
		{name: "bare digest messages disabled", ref: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", messages: false},
		{name: "bare digest wrong length", ref: "abcdef0123456789", messages: true},
		{name: "legacy md default", ref: "legacy-md:memory-notes.md", messages: true, want: true},
		{name: "legacy md kind is unknown", ref: "legacy-md:memory-notes.md", kind: "docs", messages: true},
		{name: "legacy md messages disabled", ref: "legacy-md:memory-notes.md", messages: false},
		{name: "legacy md empty", ref: "legacy-md:", messages: true},
		{name: "legacy md traversal", ref: "legacy-md:../secret.md", messages: true},
		{name: "legacy md slash", ref: "legacy-md:dir/secret.md", messages: true},
		{name: "legacy md backslash", ref: `legacy-md:dir\secret.md`, messages: true},
		{name: "remember default", ref: "remember-remember-0123456789abcdef01234567", messages: true, want: true},
		{name: "remember messages disabled", ref: "remember-remember-0123456789abcdef01234567", messages: false, want: true},
		{name: "remember docs kind", ref: "remember-remember-0123456789abcdef01234567", kind: "docs", messages: false, want: true},
		{name: "remember kind mismatch", ref: "remember-remember-0123456789abcdef01234567", kind: "topics", messages: true},
		{name: "remember empty", ref: "remember-", messages: true},
		{name: "remember traversal", ref: "remember-../secret", messages: true},
		{name: "remember slash", ref: "remember-docs/secret", messages: true},
		{name: "remember backslash", ref: `remember-docs\secret`, messages: true},
		{name: "backfill kind", ref: "kb-backfill:topics:memory-lab:c03", kind: "topics", messages: false, want: true},
		{name: "backfill kind mismatch", ref: "kb-backfill:topics:memory-lab:c03", kind: "projects", messages: true},
		{name: "backfill chats messages disabled", ref: "kb-backfill:chats:chat-1:c01", messages: false},
		{name: "backfill traversal", ref: "kb-backfill:topics:../private", messages: true},
		{name: "backfill path separator", ref: "kb-backfill:topics:memory-lab/c03", messages: true},
		{name: "backfill backslash", ref: `kb-backfill:topics:memory-lab\c03`, messages: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hindsightSourceMatches(tt.ref, tt.kind, tt.messages); got != tt.want {
				t.Fatalf("hindsightSourceMatches(%q, %q, %t) = %t, want %t", tt.ref, tt.kind, tt.messages, got, tt.want)
			}
		})
	}
}
