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
	out, err := NewWithSync(h, semanticMemoryReader{}).Tool(context.Background(), "kb_search", []byte(`{"query":"semantic"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Hindsight semantic document result", "Hindsight semantic topic result"} {
		if !strings.Contains(out, want) {
			t.Fatalf("opaque SourceRef result %q missing: %s", want, out)
		}
	}
}

func TestKBSearchOpaqueSourceRefsKeepKindAndMessageFilters(t *testing.T) {
	h := newHost(t)
	out, err := NewWithSync(h, semanticMemoryReader{}).Tool(context.Background(), "kb_search", []byte(`{"query":"semantic","kind":"topics","messages":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Hindsight semantic topic result") || strings.Contains(out, "Hindsight semantic document result") || strings.Contains(out, "Hindsight semantic result") {
		t.Fatalf("opaque SourceRef filters were not preserved: %s", out)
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
		{name: "document default", ref: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", messages: true, want: true},
		{name: "document kind is unknown", ref: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", kind: "topics", messages: true},
		{name: "document messages disabled", ref: "doc-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", messages: false},
		{name: "backfill kind", ref: "kb-backfill:topics:memory-lab:c03", kind: "topics", messages: false, want: true},
		{name: "backfill kind mismatch", ref: "kb-backfill:topics:memory-lab:c03", kind: "projects", messages: true},
		{name: "backfill traversal", ref: "kb-backfill:topics:../private", messages: true},
		{name: "backfill path separator", ref: "kb-backfill:topics:memory-lab/c03", messages: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hindsightSourceMatches(tt.ref, tt.kind, tt.messages); got != tt.want {
				t.Fatalf("hindsightSourceMatches(%q, %q, %t) = %t, want %t", tt.ref, tt.kind, tt.messages, got, tt.want)
			}
		})
	}
}
