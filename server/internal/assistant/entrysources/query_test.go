package entrysources

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

type queryReaderTest struct {
	generation uint64
	params     wire.MemoryEntriesParams
	read       func(context.Context, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
}

func (r *queryReaderTest) MemorySourcesGeneration() uint64 { return r.generation }
func (r *queryReaderTest) MemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	r.params = p
	return r.read(ctx, p)
}

func queryEntry(t *testing.T, id, text string) memoryapp.Entry {
	t.Helper()
	e, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: id, Text: text, Status: "active", OriginSpace: "main"})
	if !ok {
		t.Fatal("test memory entry was rejected")
	}
	return e
}

func TestQueryReadSendsQueryAndUnionsPool(t *testing.T) {
	reader := &queryReaderTest{read: func(_ context.Context, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
		if p.Query != "title prompt" || p.Space != "main" || len(p.Projects) != 1 || p.Projects[0] != "demo" {
			t.Fatalf("query params: %+v", p)
		}
		return []extmgr.MemorySourceRead{{Extension: "hindsight-memory", Contribution: "memory", Dataset: "notes", SceneMatched: true,
			Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "semantic", Text: "semantic result", Status: "active", OriginSpace: "main"}}}}}}
	}}
	poolEntry := queryEntry(t, "pool", "standing result")
	pool := NewQueryResult([]memoryapp.Entry{poolEntry}, true, []string{"pool"}, 10, nil, nil)
	got := QueryRead(context.Background(), reader, extmgr.MemoryReadBounds{}, wire.MemoryEntriesParams{Query: "title prompt", Space: "main", Projects: []string{"demo"}}, time.Second, pool)
	if len(got.Entries()) != 2 || got.Entries()[0].ID() != "hindsight-memory/memory/notes/semantic" || got.Entries()[1].ID() != "pool" {
		t.Fatalf("entries: %+v", got.Entries())
	}
}

func TestQueryReadEmptyQueryIsNoop(t *testing.T) {
	called := false
	reader := &queryReaderTest{read: func(context.Context, wire.MemoryEntriesParams) []extmgr.MemorySourceRead { called = true; return nil }}
	poolEntry := queryEntry(t, "pool", "standing result")
	pool := NewQueryResult([]memoryapp.Entry{poolEntry}, true, nil, 10, nil, nil)
	got := QueryRead(context.Background(), reader, extmgr.MemoryReadBounds{}, wire.MemoryEntriesParams{}, time.Second, pool)
	if called || len(got.Entries()) != 1 || got.Entries()[0].ID() != "pool" {
		t.Fatalf("empty query changed pool: called=%t entries=%+v", called, got.Entries())
	}
}

func TestQueryReadTimeoutDegrades(t *testing.T) {
	reader := &queryReaderTest{read: func(ctx context.Context, _ wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
		<-ctx.Done()
		return nil
	}}
	poolEntry := queryEntry(t, "pool", "standing result")
	pool := NewQueryResult([]memoryapp.Entry{poolEntry}, true, nil, 10, nil, nil)
	got := QueryRead(context.Background(), reader, extmgr.MemoryReadBounds{}, wire.MemoryEntriesParams{Query: "slow"}, 5*time.Millisecond, pool)
	if len(got.Entries()) != 1 || got.Entries()[0].ID() != "pool" {
		t.Fatalf("timeout changed pool: %+v", got.Entries())
	}
}
