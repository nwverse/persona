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
func (s *Service) selectRecall(ctx context.Context, req entrysources.RecallRequest, sources entrysources.RecallSources) (entrysources.RecallSelection, error) {
	assembly := req.Assembly()
	ext := sources.Extension()
	if assembly.Role() == memoryapp.RoleStanding {
		ext = memoryapp.StandingOnly(ext)
	}
	extensionBudget := min(memoryapp.StandingCeiling, memoryapp.StandingBudget(sources.ExtensionBytes(), s.memoryExtensionStandingBytes(ctx), memoryapp.StandingDefault, memoryapp.StandingCeiling, memoryExtensionStandingOptions))
	assembly = assembly.WithBudget(extensionBudget, assembly.RenderingStanding())
	legacy, sensitive, unified, unifiedSensitive := memoryapp.SelectRecall(sources.Ledger(), ext, sources.ExtensionTagged(), assembly, assembly.MemoryLanguage(), s.memoryEntryUses(ctx, sources.Ledger()), s.memoryExtensionUses(ctx, sources.ExtensionTagged()), memoryUsage)
	return entrysources.NewRecallSelection(legacy, sensitive, memoryapp.EntryBytes(legacy), unified, unifiedSensitive, memoryapp.EntryBytes(unified), nil), nil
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
	tagging := s.infoTagging(ctx)
	type floor struct {
		cats []string
		ok   bool
	}
	floors := map[string]floor{}
	floorOf := func(space string) floor {
		if f, ok := floors[space]; ok {
			return f
		}
		cats, ok := s.trackFloor(ctx, space)
		floors[space] = floor{cats, ok}
		return floors[space]
	}
	var sessions, untagged []string
	seen, seenUntagged := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		sid := e.Source.Session
		if sid == "" {
			continue
		}
		if !seen[sid] {
			seen[sid] = true
			sessions = append(sessions, sid)
		}
		if len(e.Category) == 0 && !seenUntagged[sid] {
			seenUntagged[sid] = true
			untagged = append(untagged, sid)
		}
	}
	var spaces map[string]spaceTold
	if len(sessions) > 0 {
		spaces = s.conversationSpaces(ctx, sessions)
	}
	var rows map[string][]db.InfoCategory
	readOK := true
	if st, durable := s.store().(infoCategoryStore); durable && len(untagged) > 0 {
		rctx, cancel := context.WithTimeout(ctx, infoCategoryStoreTimeout)
		var err error
		rows, err = st.InfoCategories(rctx, db.InfoCategoryConversation, untagged)
		cancel()
		if err != nil {
			s.logf("memory: entry categories: %v", err)
			readOK = false
		}
	}
	return func(e proto.AssistantEntry) infoUse {
		sid := e.Source.Session
		track, trackKnown := e.OriginSpace, true
		if sid != "" {
			told := spaces[sid]
			switch {
			case told.known && told.space != track:
				track, trackKnown = told.space, track == ""
			case !told.known && track == "":
				track, trackKnown = entryTrackUnknown, false
			}
		}
		cats, ok := normalCategories(e.Category)
		f := floorOf(track)
		known := ok && f.ok && trackKnown
		if len(cats) == 0 {
			tagged := false
			for _, r := range rows[sid] {
				tagged = true
				if !r.RemovedByUser {
					cats = append(cats, r.Category)
				}
			}
			if tagging {
				known = known && readOK && tagged && !s.infoTagWaiting.Has(sid)
			} else {
				known = known && (sid == "" || readOK)
			}
		}
		cats, _ = normalCategories(append(cats, f.cats...))
		return infoUse{Categories: cats, Known: known, SourceTrack: track}
	}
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
