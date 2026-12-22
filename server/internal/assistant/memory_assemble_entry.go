package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ledger-entry classification for the assembler (#13532, docs/assistant/health.md "Memory by scene"): the one place reading an entry's source space and categories.
type memoryEntrySource interface {
	NewestAssistantEntries(context.Context, proto.AssistantEntriesParams, bool) (proto.AssistantEntriesResult, error)
}

func (s *Service) recallExtension(ctx context.Context, req entrysources.RecallRequest) (entrysources.RecallSources, error) {
	return recallSources(nil, s.memoryExtensionEntries(ctx, req.Personal())), nil
}
func recallSources(ledger []proto.AssistantEntry, b memoryExtensionBatch) entrysources.RecallSources {
	sources := entrysources.NewRecallSources(ledger, b.Entries, b.Tagged, b.StandingBytes, b.Names)
	if b.sourceGeneration != nil {
		return sources.WithExtensionGeneration(*b.sourceGeneration)
	}
	return sources
}
func (s *Service) selectRecall(ctx context.Context, req entrysources.RecallRequest, sources entrysources.RecallSources) entrysources.RecallResult {
	assembly := req.Assembly()
	batch := memoryExtensionBatch{StandingBytes: sources.ExtensionBytes()}
	assembly = assembly.WithBudget(batch.standingBudget(s.memoryExtensionStandingBytes(ctx)), assembly.RenderingStanding())
	ledger := sources.Ledger()
	entries, sensitive := memoryapp.SelectRecall(ledger, sources.Extension(), assembly, s.memoryEntryUses(ctx, ledger), s.memoryExtensionUses(ctx, sources.ExtensionTagged()), memoryUsage)
	return entrysources.NewRecallResult(entries, sensitive)
}
func (s *Service) memoryEntrySrc() memoryEntrySource {
	if s.memoryEntries != nil {
		return s.memoryEntries
	}
	st, _ := s.store().(memoryEntrySource)
	return st
}

const entryTrackUnknown = memoryapp.UnknownTrack

func (s *Service) memoryEntryUses(ctx context.Context, entries []proto.AssistantEntry) func(proto.AssistantEntry) infoUse {
	return entrysources.LedgerUses(entries, s.infoTagging(ctx), func(ids []string) func(string) (string, bool) {
		spaces := s.conversationSpaces(ctx, ids)
		return func(id string) (string, bool) { v := spaces[id]; return v.space, v.known }
	}, func(ids []string) (map[string][]db.InfoCategory, bool) {
		st, ok := s.store().(infoCategoryStore)
		if !ok || len(ids) == 0 {
			return nil, true
		}
		rctx, cancel := context.WithTimeout(ctx, infoCategoryStoreTimeout)
		defer cancel()
		rows, err := st.InfoCategories(rctx, db.InfoCategoryConversation, ids)
		if err != nil {
			s.logf("memory: entry categories: %v", err)
		}
		return rows, err == nil
	}, func(space string) ([]string, bool) { return s.trackFloor(ctx, space) }, normalCategories, s.infoTagWaiting.Has)
}

// The memory extension is the assembler's second source (#13586): memory.entries supplies origin_space, categories, standing/rank and the optional applicability triple; memoryExtensionUses applies the same scene rules as the ledger.
const memoryExtensionIDPrefix = memoryapp.ExtensionEntryIDPrefix

type memoryExtensionEntry = memoryapp.Entry

type memoryExtensionBatch struct {
	Entries          []memoryExtensionEntry
	Tagged           bool
	Names            []string
	StandingBytes    int
	Drops            map[string]int
	sourceGeneration *uint64
	// The cache's provider and policy generation is set only for manager-backed batches.
}

func (b memoryExtensionBatch) standingBudget(owner int) int {
	return min(memoryapp.StandingCeiling, memoryapp.StandingBudget(b.StandingBytes, owner, memoryapp.StandingDefault,
		memoryapp.StandingCeiling, memoryExtensionStandingOptions))
}

type memoryExtensionSource interface {
	MemoryExtensionEntries(ctx context.Context, personal bool) (memoryExtensionBatch, error)
}

func (s *Service) memoryExtensionEntries(ctx context.Context, personal bool) memoryExtensionBatch {
	if s.memoryExtension == nil || !personal {
		return memoryExtensionBatch{}
	}
	b, err := s.memoryExtension.MemoryExtensionEntries(ctx, personal)
	if err != nil {
		s.logf("memory: extension entries: %v", err)
		return memoryExtensionBatch{}
	}
	return b
}

func (s *Service) memoryExtensionUses(ctx context.Context, tagged bool) func(proto.AssistantEntry) infoUse {
	return func(e proto.AssistantEntry) infoUse {
		cats, ok := normalCategories(e.Category)
		if !tagged {
			return infoUse{Categories: cats, SourceTrack: entryTrackUnknown}
		}
		floor, floorOK := s.trackFloor(ctx, e.OriginSpace)
		cats, _ = normalCategories(append(cats, floor...))
		return infoUse{Categories: cats, Known: ok && floorOK, SourceTrack: e.OriginSpace}
	}
}

func (s *Service) memorySources(ctx context.Context, ledger []proto.AssistantEntry, ext memoryExtensionBatch, f assembleFor) ([]proto.AssistantEntry, func(proto.AssistantEntry) infoUse) {
	if cache, ok := s.memoryExtension.(*memoryExtensionCache); ok && ext.sourceGeneration != nil &&
		*ext.sourceGeneration != cache.r.MemorySourcesGeneration() {
		ext = memoryExtensionBatch{}
	}
	return memoryapp.Sources(ledger, ext.Entries, f.Scene, f.MemoryLang, s.memoryEntryUses(ctx, ledger), s.memoryExtensionUses(ctx, ext.Tagged))
}
