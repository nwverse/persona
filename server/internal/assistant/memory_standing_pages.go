package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
)

type standingReader interface {
	StandingProjects() ([]string, bool)
	MemorySourcesGeneration() uint64
	PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams, bool) []extmgr.MemorySourceRead
}

func (s *Service) primaryStanding(ctx context.Context, f assembleFor, b memoryExtensionBatch, version *memoryapp.Version) memoryExtensionBatch {
	reader, ok := s.memoryProvider().(standingReader)
	if !ok {
		return b
	}
	projects, on := reader.StandingProjects()
	if !on {
		return b
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	generation := reader.MemorySourcesGeneration()
	ready := make(chan []memoryapp.Entry, 1)
	go func() {
		if len(f.Scene.Projects()) != 1 {
			projects = nil
		} else {
			projects = slices.DeleteFunc(slices.Clone(projects), func(id string) bool { return strings.TrimSpace(id) != f.Scene.Projects()[0] })
		}
		grants := map[string][]string{}
		if s.knowledge != nil {
			e, _ := s.knowledge.Get(ctx)
			grants = s.knowledge.StandingEvidence(ctx, e, projects)
			if grants == nil {
				ready <- nil
				return
			}
		}
		key := f.Scene.StandingScopeKey(f.MemoryRole, f.MemoryLang, f.SpaceKnown, f.MemoryCheck)
		if key == "" {
			ready <- nil
			return
		}
		raw, _ := json.Marshal(grants)
		ctx := memoryhost.WithStandingEvidence(ctx, grants)
		entries := version.SessionPages(key+string(raw), generation, func() []memoryapp.Entry {
			pages := kbtools.ReadStandingPages(ctx, reader, f.Scene)
			if len(pages) == 0 && s.logf != nil {
				s.logf("memory: no standing pages available at session start")
			}
			return pages
		})
		ready <- entries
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
