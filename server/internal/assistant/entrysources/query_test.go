package entrysources

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

type queryDeliveryStore struct{ ids [][]string }

func (q *queryDeliveryStore) InsertAssistantMemoryDelivery(_ context.Context, _ string, ids []string, _ proto.AssistantMemoryDelivery) error {
	q.ids = append(q.ids, append([]string(nil), ids...))
	return nil
}
func (q *queryDeliveryStore) ListAssistantMemoryDeliveries(context.Context, string, proto.AssistantMemoryDeliveriesParams) ([]proto.AssistantMemoryDelivery, error) {
	return nil, nil
}
func (q *queryDeliveryStore) DeleteAssistantMemoryDeliveriesBefore(context.Context, time.Time) error {
	return nil
}

type queryFakeReader struct {
	mu    sync.Mutex
	gen   uint64
	asked []wire.MemoryEntriesParams
	reads []extmgr.MemorySourceRead
	block chan struct{}
}

func (f *queryFakeReader) MemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	f.mu.Lock()
	f.asked = append(f.asked, p)
	reads, block := f.reads, f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
		}
	}
	return reads
}

func (f *queryFakeReader) MemorySourcesGeneration() uint64 { return f.gen }

func queryHitPage(id, text string) []wire.MemoryEntriesResult {
	return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{
		ID: id, Text: text, Status: "active", Layer: "fact", Domain: "general",
	}}}}
}

func TestQueryReadSendsQuerySpaceProjectsAndUnionsPool(t *testing.T) {
	r := &queryFakeReader{reads: []extmgr.MemorySourceRead{{
		Extension: "hindsight-memory", SceneMatched: true, Pages: queryHitPage("hs-hit", "semantic recall hit shared with workers"),
	}}}
	gen := uint64(7)
	r.gen = gen
	pool := NewQueryResult(nil, true, nil, 0, nil, nil)
	params := wire.MemoryEntriesParams{Query: "budget report", Space: "qa-finance", Projects: []string{"demo"}}
	out := QueryRead(context.Background(), r, extmgr.MemoryReadBounds{}, params, time.Second, pool)
	if len(r.asked) != 1 {
		t.Fatalf("asked %d reads", len(r.asked))
	}
	got := r.asked[0]
	if got.Query != "budget report" || got.Space != "qa-finance" || len(got.Projects) != 1 || got.Projects[0] != "demo" {
		t.Fatalf("params = %+v", got)
	}
	if len(out.Entries()) != 1 || !strings.Contains(out.Entries()[0].Assistant("en").Text, "semantic recall hit") {
		t.Fatalf("union missing hit: %+v", out.Entries())
	}
	if out.Generation() == nil || *out.Generation() != gen {
		t.Fatalf("generation not carried: %+v", out.Generation())
	}
	// The merged hit keeps its extension namespace and prefix, the exact
	// identity RecordDeliveries groups assistant_memory_deliveries rows by.
	ae := out.Entries()[0].Assistant("en")
	if ae.MemoryExtension != "hindsight-memory" || !strings.HasPrefix(string(ae.ID), memoryapp.ExtensionEntryIDPrefix) {
		t.Fatalf("hit lost its delivery identity: id=%s ext=%q", ae.ID, ae.MemoryExtension)
	}
	st := &queryDeliveryStore{}
	if err := memoryapp.RecordDeliveries(context.Background(), st, proto.AssistantMemoryDelivery{Scene: "handoff"}, []proto.AssistantEntry{ae}); err != nil {
		t.Fatal(err)
	}
	if len(st.ids) != 1 || len(st.ids[0]) != 1 || !strings.Contains(st.ids[0][0], "hs-hit") {
		t.Fatalf("delivery rows = %v, want the hit id", st.ids)
	}
}

// A query page addressed to a privacy space is filtered by the same scene the
// assembly uses: a work-domain main/global hit must not survive the boundary.
func TestQueryReadPrivacySpaceFiltersGlobalHit(t *testing.T) {
	r := &queryFakeReader{reads: []extmgr.MemorySourceRead{{
		Extension: "hindsight-memory", SceneMatched: true,
		Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{
			ID: "hs-global", Text: "global work fact that must not reach the health space",
			Status: "active", Layer: "fact", Domain: "work",
		}}}},
	}}}
	params := wire.MemoryEntriesParams{Query: "health plan", Space: "health"}
	out := QueryRead(context.Background(), r, extmgr.MemoryReadBounds{}, params, time.Second, NewQueryResult(nil, true, nil, 0, nil, nil))
	if len(r.asked) != 1 || r.asked[0].Space != "health" {
		t.Fatalf("read not narrowed: %+v", r.asked)
	}
	scene := memoryapp.NewScene("health", "health", nil, "").WithQuery("health plan")
	visible := scene.Entries(out.Entries(), "en")
	for _, e := range visible {
		if strings.Contains(e.Text, "global work fact") {
			t.Fatalf("global hit survived the privacy-space scene: %+v", e)
		}
	}
}

func TestQueryReadEmptyQueryIsNoop(t *testing.T) {
	r := &queryFakeReader{}
	pool := NewQueryResult(nil, true, nil, 0, nil, nil)
	out := QueryRead(context.Background(), r, extmgr.MemoryReadBounds{}, wire.MemoryEntriesParams{}, time.Second, pool)
	if len(r.asked) != 0 || len(out.Entries()) != 0 {
		t.Fatalf("empty query must not read: asked=%d", len(r.asked))
	}
}

func TestQueryReadErrorAndEmptyPageKeepPool(t *testing.T) {
	for name, reads := range map[string][]extmgr.MemorySourceRead{
		"error": {{Err: errors.New("hindsight unavailable")}},
		"empty": {{Extension: "hindsight", Pages: nil}},
	} {
		t.Run(name, func(t *testing.T) {
			r := &queryFakeReader{reads: reads}
			pool := NewQueryResult(nil, true, []string{"pool"}, 0, nil, nil)
			out := QueryRead(context.Background(), r, extmgr.MemoryReadBounds{}, wire.MemoryEntriesParams{Query: "q"}, time.Second, pool)
			if len(out.Names()) != 1 || !out.Tagged() {
				t.Fatalf("pool not preserved: %+v", out)
			}
		})
	}
}

func TestQueryReadTimeoutDegrades(t *testing.T) {
	r := &queryFakeReader{block: make(chan struct{})}
	defer close(r.block)
	start := time.Now()
	out := QueryRead(context.Background(), r, extmgr.MemoryReadBounds{}, wire.MemoryEntriesParams{Query: "q"}, 40*time.Millisecond, NewQueryResult(nil, true, nil, 0, nil, nil))
	if d := time.Since(start); d < 35*time.Millisecond || d > time.Second {
		t.Fatalf("wait = %v", d)
	}
	if len(out.Entries()) != 0 {
		t.Fatal("timeout must keep the pool")
	}
}

func TestQueryReadGenerationChangeDegrades(t *testing.T) {
	r := &queryFakeReader{gen: 1, reads: []extmgr.MemorySourceRead{{Pages: queryHitPage("hs-x", "hit")}}}
	// The reader reports a changed generation after the read by swapping gen.
	orig := r.MemorySourcesGeneration
	_ = orig
	out := QueryRead(context.Background(), &generationChangingReader{inner: r}, extmgr.MemoryReadBounds{},
		wire.MemoryEntriesParams{Query: "q"}, time.Second, NewQueryResult(nil, false, nil, 0, nil, nil))
	if len(out.Entries()) != 0 {
		t.Fatal("a generation change must discard the read")
	}
}

type generationChangingReader struct {
	inner *queryFakeReader
	n     int
}

func (g *generationChangingReader) MemorySceneReads(ctx context.Context, b extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	return g.inner.MemorySceneReads(ctx, b, p)
}

func (g *generationChangingReader) MemorySourcesGeneration() uint64 {
	g.n++
	if g.n <= 1 {
		return 1
	}
	return 2
}
