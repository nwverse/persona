package entrysources

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

// QueryTimeout bounds one query-bearing memory.entries semantic read for
// dispatch and opening assembly. Semantic providers answer such a page within
// their own interactive bound; past it the caller keeps the unfiltered pool and
// degrades instead of stalling the turn.
const QueryTimeout = 1500 * time.Millisecond

// QueryMaxLen mirrors the published memory.entries query bound; a longer query
// is rejected by semantic providers, so the host truncates first.
const QueryMaxLen = 8192

// QueryReader is the extensions' manager surface a targeted semantic read needs.
type QueryReader interface {
	MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

// QueryResult is the union of the standing pool and one query-bearing page.
// Its fields stay unexported: the application layer hands the snapshot back
// through accessors rather than exporting a record shape.
type QueryResult struct {
	entries       []memoryapp.Entry
	tagged        bool
	names         []string
	standingBytes int
	drops         map[string]int
	generation    *uint64
}

// NewQueryResult snapshots the standing pool before a query read.
func NewQueryResult(entries []memoryapp.Entry, tagged bool, names []string, standingBytes int, drops map[string]int, generation *uint64) QueryResult {
	return QueryResult{entries: entries, tagged: tagged, names: names, standingBytes: standingBytes, drops: drops, generation: generation}
}

func (r QueryResult) Entries() []memoryapp.Entry      { return r.entries }
func (r QueryResult) Tagged() bool                    { return r.tagged }
func (r QueryResult) Names() []string                { return r.names }
func (r QueryResult) StandingBytes() int             { return r.standingBytes }
func (r QueryResult) Drops() map[string]int          { return r.drops }
func (r QueryResult) Generation() *uint64            { return r.generation }

// QueryRead runs one bounded query-bearing semantic read and unions its hits
// with the standing pool. An empty query is a no-op: the unfiltered pool already
// serves standing entries and semantic providers return an empty page without a
// query. A timeout, provider error, empty page or generation change degrades to
// the pool. The assembly re-applies scene and visibility rules, so a query page
// can never widen the pool's privacy boundary.
func QueryRead(ctx context.Context, r QueryReader, bounds extmgr.MemoryReadBounds, params wire.MemoryEntriesParams, wait time.Duration, pool QueryResult) QueryResult {
	q := strings.TrimSpace(params.Query)
	if q == "" || r == nil {
		return pool
	}
	if len(q) > QueryMaxLen {
		params.Query = q[:QueryMaxLen]
	}
	if wait <= 0 {
		wait = QueryTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	gen := r.MemorySourcesGeneration()
	reads := r.MemorySceneReads(ctx, bounds, params)
	if ctx.Err() != nil || gen != r.MemorySourcesGeneration() {
		return pool
	}
	if !queryHasPages(reads) {
		return pool
	}
	merged := mergeQueryReads(reads)
	if len(merged.Entries()) == 0 {
		return pool
	}
	out := pool
	out.entries = memoryapp.Combine(merged.Entries(), pool.entries)
	out.standingBytes = max(pool.standingBytes, merged.Budget())
	out.drops = memoryapp.MergeDrops(pool.drops, merged.Drops())
	out.names = memoryapp.MergeIDs(pool.names, merged.Names())
	if pool.entries != nil || pool.names != nil || pool.drops != nil || pool.standingBytes != 0 {
		out.tagged = pool.tagged && merged.Tagged()
	} else {
		out.tagged = merged.Tagged()
	}
	g := gen
	out.generation = &g
	return out
}

func queryHasPages(reads []extmgr.MemorySourceRead) bool {
	for _, r := range reads {
		if r.Err == nil && len(r.Pages) > 0 {
			return true
		}
	}
	return false
}

func mergeQueryReads(reads []extmgr.MemorySourceRead) memoryapp.Merged {
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	return memoryapp.MergeSources(sources)
}
