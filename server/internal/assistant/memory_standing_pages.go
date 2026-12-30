package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

type standingReader interface {
	StandingPagesEnabled() bool
	MemorySourcesGeneration() uint64
	PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams, bool) []extmgr.MemorySourceRead
}

func (s *Service) primaryStanding(ctx context.Context, f assembleFor, b memoryExtensionBatch, version *memoryapp.Version) memoryExtensionBatch {
	reader, ok := s.memoryProvider().(standingReader)
	if !ok || !reader.StandingPagesEnabled() {
		return b
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	generation := reader.MemorySourcesGeneration()
	ready := make(chan []memoryapp.Entry, 1)
	go func() {
		key := f.Scene.StandingScopeKey(f.MemoryRole, f.MemoryLang, f.SpaceKnown, f.MemoryCheck)
		entries := version.SessionPages(key, generation, func() []memoryapp.Entry {
			pages := kbtools.ReadStandingPages(ctx, reader, f.Scene)
			if len(pages) == 0 && s.logf != nil {
				s.logf("memory: no standing pages available at session start")
			}
			return pages
		})
		if len(entries) > 0 {
			e, err := s.knowledge.Get(ctx)
			if err == nil {
				ready <- kbtools.LiveStandingPages(ctx, e, f.Scene, entries, s.rulebooks().ApprovedGlobalRule)
				return
			}
		}
		ready <- nil
	}()
	select {
	case entries := <-ready:
		if len(entries) > 0 && ctx.Err() == nil && generation == reader.MemorySourcesGeneration() {
			return memoryExtensionBatch{sessionPages: true, Entries: entries, Tagged: true, SourceGeneration: &generation}
		}
	case <-ctx.Done():
	}
	if ctx.Err() != nil && s.logf != nil {
		s.logf("memory: standing page deadline exceeded")
	}
	return memoryExtensionBatch{}
}
