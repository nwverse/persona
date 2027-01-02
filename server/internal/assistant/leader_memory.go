package assistant

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// leaderProjectMemoryMax caps the extension project memory injected into a leader conversation.
	leaderProjectMemoryMax = 1536
	// leaderDecisionsMax caps the scoped user decisions injected into a leader conversation's snapshot.
	leaderDecisionsMax = 1536
	// leaderDecisionsMaxCount bounds the number of user decisions injected into one snapshot.
	leaderDecisionsMaxCount = 12
)

// withLeaderMemoryWith appends a leader conversation's bound-project extension memory and active scoped user decisions
// to its snapshot. Because the node sends full snapshot sections on start, resume, and after compaction (and only
// changed sections between turns), leaders deterministically receive these blocks without restarting their process.
func (s *Service) withLeaderMemoryWith(ctx context.Context, machine, session, snapshot string, dedup *memrecall.TurnDedup) string {
	if !s.supervisionRoleOf(ctx, session).IsLeader() {
		return snapshot
	}
	snapshot = appendSnapshotSection(snapshot, s.rulebooks().LeaderSection(ctx, machine, session, dedup, s.ownersPersonal, normalizeMemoryLine))
	if !s.ownersPersonal(ctx, machine, session) {
		return snapshot
	}
	snapshot = appendSnapshotSection(snapshot, s.leaderDirectionContextSectionWith(ctx, machine, session, dedup))
	snapshot = appendSnapshotSection(snapshot, s.leaderProjectMemorySectionWith(ctx, machine, session, dedup))
	snapshot = appendSnapshotSection(snapshot, s.leaderKBMemorySection(ctx, machine, session))
	return appendSnapshotSection(snapshot, s.leaderDecisionsSection(ctx, machine, session))
}

func (s *Service) leaderDirectionContextEntriesWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) (string, []prompts.RecoveryEntry) {
	if !s.supervisionRoleOf(ctx, session).IsLeader() || !s.ownersPersonal(ctx, machine, session) {
		return "", nil
	}
	if d := s.directions().Of(session); d != nil && d.EndedAt != nil {
		return "", nil
	}
	name := cmp.Or(oneLine(s.leaderNames(ctx, []string{session})[session]), session)
	return name, memoryapp.LeaderDirectionEntries(session, name, leaderProjectMemoryMax, s.directionExtensionContext(ctx, []string{session})[session], dedup, normalizeMemoryLine)
}

func (s *Service) leaderDirectionContextSectionWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) string {
	name, entries := s.leaderDirectionContextEntriesWith(ctx, machine, session, dedup)
	return convpins.RenderLeaderDirectionSection(name, entries)
}

// leaderBoundProject returns the active direction's bound KB project slug and display name (falling back to slug).
func (s *Service) leaderBoundProject(ctx context.Context, session string) (slug, name string) {
	d := s.directions().Of(session)
	if d == nil || d.EndedAt != nil {
		return "", ""
	}
	slug = cmp.Or(d.Project, s.convProjects.Project(ctx, s.store(), session))
	if slug == "" {
		return "", ""
	}
	names, _ := s.projectNames(ctx, slug)
	return slug, cmp.Or(oneLine(names[slug]), slug)
}

// leaderProjectMemoryEntriesWith gathers extension project memory for leader session's bound project from both
// prompts/projects/<slug>.md (via projectExtensionContext, for non-memory_sources extensions) and memory_sources
// entries matching the bound project's slug or name (non-sensitive, deduplicated against standing), capped at
// leaderProjectMemoryMax bytes.
func (s *Service) leaderProjectMemoryEntriesWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) (projectName string, entries []prompts.RecoveryEntry) {
	if !s.supervisionRoleOf(ctx, session).IsLeader() || !s.ownersPersonal(ctx, machine, session) {
		return "", nil
	}
	slug, name := s.leaderBoundProject(ctx, session)
	if slug == "" {
		return "", nil
	}
	delivered, rendered := []proto.AssistantEntry(nil), map[string]int(nil)
	defer func() { s.journalMemory(ctx, session, "leader", "leader_project", delivered, rendered, slug) }()
	f := assembleFor{}
	s.checkMemoryApplicability(ctx, &f, session, "leader", slug)
	b := s.turnExtensionMemoryBatch(ctx)
	checkDedup := dedup
	if checkDedup == nil {
		checkDedup = s.standingTurnDedup(ctx, machine, session, b)
	}
	var tail func(memoryapp.Entry) string
	if f.MemoryCheck {
		tail = func(e memoryapp.Entry) string { return e.Provenance(f.MemoryPlace, f.MemoryMain, f.MemoryLang) }
	}
	blocks := s.projectExtensionContext(ctx, []string{slug})[slug]
	visible := s.nonSensitiveExtensionEntries(ctx, session, b, f)
	entries, delivered, rendered = memoryapp.LeaderProjectEntries(slug, name, f.MemoryLang, leaderProjectMemoryMax, blocks, visible, checkDedup, normalizeMemoryLine, tail)
	return name, entries
}

func (s *Service) leaderProjectMemorySectionWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) string {
	projectName, entries := s.leaderProjectMemoryEntriesWith(ctx, machine, session, dedup)
	return convpins.RenderLeaderProjectSection(answerLanguage(s.hello(ctx).Locale), projectName, entries, prompts.RenderLeaderProjectMemory)
}

func (s *Service) leaderKBMemoryEntries(ctx context.Context, machine, session string) (string, []prompts.RecoveryEntry) {
	if !s.supervisionRoleOf(ctx, session).IsLeader() || !s.ownersPersonal(ctx, machine, session) {
		return "", nil
	}
	if space, known := s.conversationSpace(ctx, session); known && space != "" && workerOutcomeBlocked(s.trackPolicy(ctx, space)) {
		return "", nil
	}
	if c, ok := s.session(ctx, machine, session); ok && workerOutcomeBlocked(s.trackPolicy(ctx, runSpace(c))) {
		return "", nil
	}
	slug, name := s.leaderBoundProject(ctx, session)
	e, err := s.knowledge.Get(ctx)
	if slug == "" || err != nil || e == nil {
		return "", nil
	}
	mem, ok := e.ProjectMemoryForDispatch(slug, 0, projectDecisionsMost, projectPitfallsMost)
	var lessons []kb.ProjectMemoryRecord
	if s.taskLessons(ctx) {
		lessons = kb.LessonsToShow(e.ProjectLessons(slug).Live, time.Now())
	}
	if !ok && len(lessons) == 0 {
		return "", nil
	}
	raw := kb.FormatLeaderKBMemory(slug, mem, lessons, leaderProjectMemoryMax)
	out := make([]prompts.RecoveryEntry, 0, len(raw))
	for _, r := range raw {
		if text := oneLine(prompts.ContextBody(r.Text())); text != "" {
			out = append(out, prompts.RecoveryEntry{Source: r.Source(), Text: text})
		}
	}
	return name, out
}

func (s *Service) leaderKBMemorySection(ctx context.Context, machine, session string) string {
	projectName, entries := s.leaderKBMemoryEntries(ctx, machine, session)
	return convpins.RenderLeaderProjectSection(answerLanguage(s.hello(ctx).Locale), projectName, entries, prompts.RenderLeaderKBMemory)
}

func entryTodoID(e proto.AssistantEntry) string      { return entrysources.DecisionTodo(e) }
func entryDirectionID(e proto.AssistantEntry) string { return entrysources.DecisionDirection(e) }

// scopedLedgerUserDecisions reads active, non-expired user decisions from the unified ledger visible to session.
// Both main and leader snapshots age out non-standing decisions (livesnapshot.RecentDecision), and
// decisions linked to a completed or closed to-do are filtered automatically. Outside main chat, task- or
// direction-scoped decisions never leak globally across unrelated directions; only truly unscoped global decisions
// (excluding cards answered outside main chat, #25801), decisions scoped to the direction's bound project/direction,
// and decisions sourced from or relayed via session are kept. Results are returned newest first within maxBytes and
// leaderDecisionsMaxCount.
func (s *Service) scopedLedgerUserDecisions(ctx context.Context, machine, session string, main bool, projectSlug string, maxBytes int) []prompts.RecoveryEntry {
	if maxBytes <= 0 {
		return nil
	}
	return formatLedgerDecisions(s.visibleLedgerUserDecisions(ctx, machine, session, main, projectSlug).Entries, maxBytes)
}

// Keep the original scope and source until the consumer has narrowed the selection.
func (s *Service) visibleLedgerUserDecisions(ctx context.Context, machine, session string, main bool, projectSlug string) assembled {
	if machine == "" || machine != s.settings(ctx).MachineID {
		return assembled{}
	}
	if s.isGuest(ctx, machine, session) {
		return assembled{}
	}
	raw, err := s.memoryEntriesFor(ctx, proto.AssistantEntriesParams{Type: "decision", By: "user"}, true)
	if err != nil || len(raw) == 0 {
		return assembled{}
	}
	now := time.Now().UTC()
	todosLoaded := false
	lookupTodo := func(id string) (todobook.Todo, bool) {
		if id == "" {
			return todobook.Todo{}, false
		}
		if !todosLoaded && s.todoDB() != nil {
			todosLoaded = true
			_ = s.ensureTodosLoaded(ctx)
		}
		return s.book().Now(id)
	}
	var scoped []proto.AssistantEntry
	for _, e := range raw {
		if e.By != "user" || e.Status != "active" {
			continue
		}
		todoID := entryTodoID(e)
		var todo todobook.Todo
		var hasTodo bool
		if todoID != "" {
			todo, hasTodo = lookupTodo(todoID)
			if hasTodo && todo.DoneAt != nil {
				continue
			}
		}
		if !livesnapshot.RecentDecision(e, hasTodo, now) {
			continue
		}
		if main {
			scoped = append(scoped, e)
			continue
		}
		dirID := entryDirectionID(e)
		matchesSession := e.Source.Session == session || slices.Contains(e.RelayedVia, session)
		matchesProject := projectSlug != "" && slices.Contains(e.Scope.Project, projectSlug)
		matchesDir := dirID != "" && dirID == session
		matchesTodo := hasTodo && ((todo.Supervision != nil && todo.Supervision.Supervisor == session) ||
			todo.Origin == session ||
			(todo.DirectionID != "" && todo.DirectionID == session) ||
			(projectSlug != "" && todo.Project == projectSlug))
		var inScope bool
		if len(e.Scope.Project) > 0 || todoID != "" || dirID != "" {
			inScope = matchesSession || matchesProject || matchesDir || matchesTodo
		} else {
			inScope = (e.Source.Card == "" || s.isMain(ctx, e.Source.Session)) || matchesSession
		}
		if inScope {
			scoped = append(scoped, e)
		}
	}
	if len(scoped) == 0 {
		return assembled{}
	}
	return s.recallMemory(ctx, session, scoped)
}

func formatLedgerDecisions(visible []proto.AssistantEntry, maxBytes int) []prompts.RecoveryEntry {
	return entrysources.DecisionEntries(visible, maxBytes, leaderDecisionsMaxCount, normalizeMemoryLine)
}

func (s *Service) leaderDecisionsSection(ctx context.Context, machine, session string) string {
	if !s.supervisionRoleOf(ctx, session).IsLeader() || !s.ownersPersonal(ctx, machine, session) {
		return ""
	}
	slug, _ := s.leaderBoundProject(ctx, session)
	return convpins.RenderLeaderDecisionsSection(answerLanguage(s.hello(ctx).Locale), s.scopedLedgerUserDecisions(ctx, machine, session, false, slug, leaderDecisionsMax))
}
