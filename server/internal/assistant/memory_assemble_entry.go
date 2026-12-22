package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ledger-entry classification for the assembler (#13532, docs/assistant/health.md "Memory by scene"): the one place reading an entry's source space and categories.
type memoryEntrySource = memoryapp.EntrySource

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

func (s *Service) supervisionRecallOn() bool {
	cfg, err := readOwnConfig(s.repositoryConfig)
	return err == nil && cfg.Assistant != nil && cfg.Assistant.SupervisionRecall
}

func (s *Service) supervisionMemoryScope(ctx context.Context, machine, to, task string, worker bool) (memoryapp.SupervisionScope, Todo, bool) {
	t, ok := s.todoNow(task)
	ref, supervisor := to, supervisorOf(t)
	role := "leader"
	if !ok || t.DoneAt != nil || t.Cancelled() || supervisor == "" || t.Origin == "" ||
		!s.canReadPersonalMemory(ctx, machine, to) || s.isBackground(ctx, to) {
		return memoryapp.SupervisionScope{}, t, false
	}
	switch {
	case worker:
		role, ref = "worker", leaderRef(machine, to)
		if !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.active() && a.SessionID == to && s.canonical(a.MachineID) == s.canonical(machine)
		}) {
			return memoryapp.SupervisionScope{}, t, false
		}
	case s.isLeaderSession(machine, to):
		ref = leaderRef(machine, to)
		if lead, _, found := s.leaderSupervisor(t); !found || lead.MachineID != s.canonical(machine) || lead.SessionID != to {
			return memoryapp.SupervisionScope{}, t, false
		}
	default:
		if !s.canReviewLedger(ctx, to, t, t.Supervision) || s.canonical(s.directionMachineNow(ctx, to)) != s.canonical(machine) {
			return memoryapp.SupervisionScope{}, t, false
		}
		if s.isMain(ctx, to) {
			role = "main"
		}
	}
	spaces := s.conversationSpaces(ctx, []string{ref, t.Origin, supervisor})
	space := spaces[ref].space
	for _, id := range []string{ref, t.Origin, supervisor} {
		v := spaces[id]
		if !v.known || v.space != space || len(v.spaces) > 1 {
			return memoryapp.SupervisionScope{}, t, false
		}
	}
	if worker && workerOutcomeBlocked(s.trackPolicy(ctx, space)) ||
		slices.ContainsFunc(t.Spaces, func(link TodoSpace) bool { return link.Space != space }) {
		return memoryapp.SupervisionScope{}, t, false
	}
	return memoryapp.NewSupervisionScope(machine, space, t.Project, task, role), t, true
}

func (s *Service) recallSupervision(ctx context.Context, machine, to, task, query string, worker, decisionsOnly bool) ([]proto.AssistantEntry, error) {
	scope, t, ok := s.supervisionMemoryScope(ctx, machine, to, task, worker)
	if !ok {
		return nil, entrysources.ErrSupervisionScopeChanged
	}
	space := scope.Space()
	profile := s.spaceProfile(ctx, space)
	if t.Project != "" {
		profile.Projects = []string{t.Project}
	}
	assembly := scope.Assembly(memoryapp.NewScene(space, profile.Domain, profile.Projects, profile.Assembly), query, time.Now().In(s.location(ctx)), answerLanguage(s.hello(ctx).Locale), func(ref string) bool {
		cur, ok := s.todoNow(ref)
		return !ok || cur.DoneAt != nil || cur.Cancelled()
	})
	var generation func() uint64
	currentSource := func() bool { return true }
	if c, ok := s.memoryExtension.(*memoryExtensionCache); ok && !decisionsOnly {
		generation = c.r.MemorySourcesGeneration
		cache := c.cache()
		revision := cache.RecallVersion()
		currentSource = func() bool { return cache.RecallCurrent(revision) }
	}
	var ledger memoryapp.EntrySource
	if !worker {
		ledger = s.memoryEntrySrc()
	}
	entries, err := entrysources.ReadSupervision(ctx, scope, assembly, ledger, func(ctx context.Context) (entrysources.RecallSources, error) {
		if s.memoryExtension == nil || decisionsOnly {
			return entrysources.RecallSources{}, nil
		}
		b, err := s.memoryExtension.MemoryExtensionEntries(ctx, true)
		return recallSources(nil, b), err
	}, generation, func(ctx context.Context, sources entrysources.RecallSources) []proto.AssistantEntry {
		rows := slices.DeleteFunc(sources.Ledger(), func(e proto.AssistantEntry) bool {
			return !entrysources.SupervisionTagsMatch(e.Tag, task, to, supervisorOf(t), t.DirectionID) ||
				e.Source.Card != "" && e.Source.Session != to && e.Source.Session != t.Origin && entryTodoID(e) != task
		})
		rules := s.trackRules(ctx, space)
		return scope.SupervisionEntries(rows, sources.Extension(), assembly, sources.ExtensionTagged(), decisionsOnly, s.memoryEntryUses(ctx, rows), s.memoryExtensionUses(ctx, sources.ExtensionTagged()), func(info infoUse, sc scene) usageRule {
			info.Rules = rules
			return memoryUsage(info, sc)
		})
	})
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	current, taskNow, ok := s.supervisionMemoryScope(ctx, machine, to, task, worker)
	if !ok || current != scope || !taskNow.UpdatedAt.Equal(t.UpdatedAt) ||
		supervisorOf(taskNow) != supervisorOf(t) || !currentSource() || !s.supervisionRecallOn() {
		return nil, entrysources.ErrSupervisionScopeChanged
	}
	return entries, nil
}

func (s *Service) prepareSupervisionRecall(ctx context.Context, machine, to, text string, limit int, signals []superviseSignal, worker, decisionsOnly bool) (string, func(bool)) {
	if !slices.ContainsFunc(signals, supervisionRecallSignal) || !s.supervisionRecallOn() {
		return text, func(bool) {}
	}
	return entrysources.PrepareSupervision(ctx, text, limit-len(text), func(ctx context.Context) ([]proto.AssistantEntry, error) {
		if machine == "" && decisionsOnly {
			machine = s.directionMachineNow(ctx, to)
		}
		for _, g := range signals {
			if !supervisionRecallSignal(g) {
				continue
			}
			query := strings.Join(append([]string{g.Detail, g.Ask}, g.Evidence...), "\n")
			// A digest shares one optional section and one budget across its signals.
			return s.recallSupervision(ctx, machine, to, g.Todo, clip(query, 2400), worker, decisionsOnly)
		}
		return nil, nil
	}, s.logf)
}

func supervisionRecallSignal(g superviseSignal) bool {
	if g.Todo == "" || g.OriginOnly {
		return false
	}
	switch g.Kind {
	case sigReport:
		return g.Report == upReportDone || g.Report == upReportBlocked || g.Report == upReportQuestion
	case sigStalled, sigNoProgress, sigTimedOut, sigNeedsYou, sigDecide:
		return true
	default:
		return false
	}
}

func (s *Service) supervisionDecisionRecall(ctx context.Context, machine, to, task, query string) func(*string, *error) {
	section, receipt := s.prepareSupervisionRecall(ctx, machine, to, "", eventFYIBytes, []superviseSignal{{Todo: task, Kind: sigDecide, Detail: query}}, false, true)
	return entrysources.SupervisionReviewReply(section, receipt)
}
