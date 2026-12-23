package entrysources

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

// QueryTimeout bounds one query-bearing memory.entries read. A slow provider
// degrades to the already cached pool so dispatch never waits on the engine.
const QueryTimeout = 1500 * time.Millisecond

const QueryMaxLen = 8192

// QueryReader is the extension-manager surface needed for a targeted read.
type QueryReader interface {
	MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

// primaryQueryReader is implemented by the manager when a primary binding is
// selected. Supplemental sources must not add entries to a handoff query.
type primaryQueryReader interface {
	PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
}

type QueryResult struct {
	entries       []memoryapp.Entry
	tagged        bool
	names         []string
	standingBytes int
	drops         map[string]int
	generation    *uint64
}

func NewQueryResult(entries []memoryapp.Entry, tagged bool, names []string, standingBytes int, drops map[string]int, generation *uint64) QueryResult {
	return QueryResult{entries: entries, tagged: tagged, names: names, standingBytes: standingBytes, drops: drops, generation: generation}
}

func (r QueryResult) Entries() []memoryapp.Entry { return r.entries }
func (r QueryResult) Tagged() bool               { return r.tagged }
func (r QueryResult) Names() []string            { return r.names }
func (r QueryResult) StandingBytes() int         { return r.standingBytes }
func (r QueryResult) Drops() map[string]int      { return r.drops }
func (r QueryResult) Generation() *uint64        { return r.generation }

// QueryRead unions one query-bearing page with the standing pool. Empty,
// failed, timed-out or generation-stale reads retain the pool unchanged.
func QueryRead(ctx context.Context, r QueryReader, bounds extmgr.MemoryReadBounds, params wire.MemoryEntriesParams, wait time.Duration, pool QueryResult) QueryResult {
	query := strings.TrimSpace(params.Query)
	if query == "" || r == nil {
		return pool
	}
	if len(query) > QueryMaxLen {
		params.Query = query[:QueryMaxLen]
	}
	if wait <= 0 {
		wait = QueryTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	generation := r.MemorySourcesGeneration()
	var reads []extmgr.MemorySourceRead
	if primary, ok := r.(primaryQueryReader); ok {
		reads = primary.PrimaryMemorySceneReads(readCtx, bounds, params)
	} else {
		reads = r.MemorySceneReads(readCtx, bounds, params)
	}
	if readCtx.Err() != nil || generation != r.MemorySourcesGeneration() || !queryHasPages(reads) {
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
	out.generation = &generation
	return out
}

func queryHasPages(reads []extmgr.MemorySourceRead) bool {
	for _, read := range reads {
		if read.Err == nil && len(read.Pages) > 0 {
			return true
		}
	}
	return false
}

func mergeQueryReads(reads []extmgr.MemorySourceRead) memoryapp.Merged {
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, read := range reads {
		sources = append(sources, memoryapp.ReadSource(read.Extension, read.Contribution, read.Dataset, read.Name, read.Pages, read.Drops, read.SceneMatched, read.Err != nil))
	}
	return memoryapp.MergeSources(sources)
}
