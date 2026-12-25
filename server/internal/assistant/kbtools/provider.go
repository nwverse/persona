package kbtools

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

func MergeProviderReads(reads []extmgr.MemorySourceRead) memoryapp.Merged {
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	return memoryapp.MergeSources(sources)
}

func ReadScene(ctx context.Context, provider interface{ MemorySourcesGeneration() uint64 }, scene memoryapp.Scene, auto bool, pool memoryapp.Merged) memoryapp.Merged {
	reader, ok := provider.(interface {
		MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	})
	if !ok {
		return pool
	}
	configured := memoryapp.SceneConfigured(provider)
	timeout := 350 * time.Millisecond
	if configured {
		timeout = semanticSearchTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	gen := provider.MemorySourcesGeneration()
	if pool.Generation() != nil && *pool.Generation() != gen {
		pool = memoryapp.Merged{}
	}
	params := scene.Request(auto)
	if configured && (!memoryQueryAllowed(params.Query) || strings.HasPrefix(params.Space, "guest-")) {
		return pool
	}
	reads := reader.MemorySceneReads(ctx, extmgr.DefaultMemoryReadBounds(), params)
	if gen != provider.MemorySourcesGeneration() || configured && ctx.Err() != nil {
		return memoryapp.Merged{}
	}

	if !slices.ContainsFunc(reads, func(r extmgr.MemorySourceRead) bool { return r.Err == nil && len(r.Pages) > 0 }) {
		return pool
	}
	return MergeProviderReads(reads).WithPool(pool, gen)
}

// Primary reads share the transport, validation and ordering contract. Search
// may use a partial result, automatic facts and worker grants fail closed.
type primaryRead uint8

const (
	searchRead primaryRead = iota
	mainRead
	workerRead
)

func recallPrimary(ctx context.Context, reader memorySearchReader, p wire.MemoryEntriesParams, private bool, plan primaryRead) (memoryapp.Merged, bool) {
	if ctx.Err() != nil || !memoryQueryAllowed(p.Query) {
		return memoryapp.Merged{}, false
	}
	bounds := extmgr.DefaultMemoryReadBounds()
	if plan != searchRead {
		bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 2
	}
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, p, private)
	if ctx.Err() != nil || len(reads) == 0 {
		return memoryapp.Merged{}, false
	}
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		if plan != searchRead && (r.Err != nil || !r.SceneMatched || len(r.Drops) > 0 || len(r.Pages) == 0 || slices.ContainsFunc(r.Pages, func(page wire.MemoryEntriesResult) bool { return !page.Tagged })) {
			return memoryapp.Merged{}, false
		}
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	merged := memoryapp.MergeSearchSources(sources)
	return merged, plan == searchRead || merged.Tagged() && len(merged.SemanticDrops()) == 0
}
