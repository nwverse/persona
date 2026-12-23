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
		Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "semantic-1", Text: "Hindsight semantic result", SourceRef: "docs/semantic.json", Status: "active"}}}}}}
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
