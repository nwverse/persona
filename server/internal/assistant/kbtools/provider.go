package kbtools

import (
	"context"
	"slices"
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
	timeout := 350 * time.Millisecond
	if memoryapp.SceneConfigured(provider) {
		timeout = 1500 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	gen := provider.MemorySourcesGeneration()
	if pool.Generation() != nil && *pool.Generation() != gen {
		pool = memoryapp.Merged{}
	}
	configured := memoryapp.SceneConfigured(provider)
	reads := reader.MemorySceneReads(ctx, extmgr.DefaultMemoryReadBounds(), scene.Request(auto))
	if gen != provider.MemorySourcesGeneration() {
		return memoryapp.Merged{}
	}
	if configured {
		pool = memoryapp.Merged{}
	}
	if !slices.ContainsFunc(reads, func(r extmgr.MemorySourceRead) bool { return r.Err == nil && len(r.Pages) > 0 }) {
		return pool
	}
	return MergeProviderReads(reads).WithPool(pool, gen)
}
