package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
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
	snapshot = appendSnapshotSection(snapshot, s.leaderProjectMemorySectionWith(ctx, machine, session, dedup))
	snapshot = appendSnapshotSection(snapshot, s.leaderKBMemorySection(ctx, machine, session))
	return appendSnapshotSection(snapshot, s.leaderDecisionsSection(ctx, machine, session))
}

// leaderBoundProject returns the active direction's bound KB project slug and display name (falling back to slug).
func (s *Service) leaderBoundProject(ctx context.Context, session string) (slug, name string) {
	d := s.directionOf(session)
	if d == nil || d.EndedAt != nil || d.Project == "" {
		return "", ""
	}
	slug, name = d.Project, d.Project
	if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
		if p, ok := kbProjectBySlug(e, slug); ok && strings.TrimSpace(p.Name) != "" {
			name = oneLine(p.Name)
		}
	}
	return slug, name
}

// leaderProjectMemoryEntries gathers extension project memory for leader session's bound project from both
// prompts/projects/<slug>.md (via projectExtensionContext, for non-memory_sources extensions) and memory_sources
// entries matching the bound project's slug or name (non-sensitive, deduplicated against standing), capped at
// leaderProjectMemoryMax bytes.
func (s *Service) leaderProjectMemoryEntries(ctx context.Context, machine, session string) (string, []prompts.RecoveryEntry) {
	return s.leaderProjectMemoryEntriesWith(ctx, machine, session, nil)
}

func (s *Service) leaderProjectMemoryEntriesWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) (projectName string, entries []prompts.RecoveryEntry) {
	if !s.supervisionRoleOf(ctx, session).IsLeader() || !s.ownersPersonal(ctx, machine, session) {
		return "", nil
	}
	slug, name := s.leaderBoundProject(ctx, session)
	if slug == "" {
		return "", nil
	}
	var delivered []proto.AssistantEntry
	defer func() { s.journalMemory(ctx, session, "leader", "leader_project", delivered, slug) }()
	f := assembleFor{}
	s.checkMemoryApplicability(ctx, &f, session, "leader", slug)
	left := leaderProjectMemoryMax
	seenNorm := map[string]bool{}
	b := s.cachedExtensionMemoryBatch(ctx)
	checkDedup := dedup
	if checkDedup == nil {
		checkDedup = s.standingTurnDedup(ctx, machine, session, b)
	}
	addLine := func(source, raw string, whole ...bool) bool {
		line := oneLine(prompts.ContextBody(raw))
		if line == "" || left <= 0 {
			return false
		}
		norm := normalizeMemoryLine(line)
		if norm == "" || seenNorm[norm] || checkDedup.Has("", norm) {
			return false
		}
		if len(line) > left {
			if len(whole) > 0 && whole[0] || left < 32 {
				return false
			}
			line = clipUTF8Bytes(line, left)
			if line == "" {
				return false
			}
		}
		seenNorm[norm] = true
		left -= len(line)
		entries = append(entries, prompts.RecoveryEntry{Source: source, Text: line})
		return true
	}

	// 1. Extension prompts/projects blocks.
	if extBlocks := s.projectExtensionContext(ctx, []string{slug})[slug]; len(extBlocks) > 0 {
		for _, blk := range extBlocks {
			src := "project/" + slug + "/extension"
			if blk.Name != "" {
				src += "/" + blk.Name
			}
			for _, ln := range strings.Split(strings.ReplaceAll(blk.Text, "\r\n", "\n"), "\n") {
				ln = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "- "))
				if ln == "" {
					continue
				}
				if addLine(src, ln) {
					checkDedup.Add("", normalizeMemoryLine(ln))
				}
				if left == 0 {
					return name, entries
				}
			}
		}
	}

	// 2. memory_sources entries bound to this project via unified memrecall.EntryProjectMatch.
	if len(b.Entries) == 0 || left <= 0 {
		return name, entries
	}
	visible := s.nonSensitiveExtensionEntries(ctx, session, b, f)
	for _, entry := range memoryapp.ProjectHits(visible, slug, name, checkDedup, normalizeMemoryLine) {
		e := entry.Assistant(f.MemoryLang)
		text := e.Text
		if f.MemoryCheck {
			text += entry.Provenance(f.MemoryPlace, f.MemoryMain, f.MemoryLang)
		}
		if addLine("project/"+slug+"/memory/"+entry.ID(), text, f.MemoryCheck) {
			checkDedup.Add(string(e.ID), normalizeMemoryLine(e.Text))
			delivered = append(delivered, proto.AssistantEntry{ID: e.ID, MemoryExtension: e.MemoryExtension})
		}
		if left == 0 {
			break
		}
	}
	return name, entries
}

func (s *Service) leaderProjectMemorySectionWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) string {
	projectName, entries := s.leaderProjectMemoryEntriesWith(ctx, machine, session, dedup)
	return memoryapp.RenderLeaderProjectSection(answerLanguage(s.hello(ctx).Locale), projectName, entries, prompts.RenderLeaderProjectMemory)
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
	return name, entrysources.ProjectRecoveryEntries(kb.FormatLeaderKBMemory(slug, mem, lessons, leaderProjectMemoryMax))
}

func (s *Service) leaderKBMemorySection(ctx context.Context, machine, session string) string {
	projectName, entries := s.leaderKBMemoryEntries(ctx, machine, session)
	return memoryapp.RenderLeaderProjectSection(answerLanguage(s.hello(ctx).Locale), projectName, entries, prompts.RenderLeaderKBMemory)
}

func entryTodoID(e proto.AssistantEntry) string {
	return entrysources.EntryTagValue(e.Tag, entryTagTodoPrefix)
}

func entryDirectionID(e proto.AssistantEntry) string {
	return entrysources.EntryTagValue(e.Tag, entryTagDirectionPrefix)
}

// scopedLedgerUserDecisions reads active, non-expired user decisions from the unified ledger visible to session.
// Both main and leader snapshots age out non-standing decisions (livesnapshot.RecentDecision), and
// decisions linked to a completed or closed to-do are filtered automatically. Outside main chat, task- or
// direction-scoped decisions never leak globally across unrelated directions; only truly unscoped global decisions
// (excluding cards answered outside main chat, #25801), decisions scoped to the direction's bound project/direction,
// and decisions sourced from or relayed via session are kept. Results are returned newest first within maxBytes and
// leaderDecisionsMaxCount.
func (s *Service) scopedLedgerUserDecisions(ctx context.Context, machine, session string, main bool, projectSlug string, maxBytes int) []prompts.RecoveryEntry {
	if maxBytes <= 0 || machine == "" || machine != s.settings(ctx).MachineID {
		return nil
	}
	if s.isGuest(ctx, machine, session) {
		return nil
	}
	raw, err := s.memoryEntriesFor(ctx, proto.AssistantEntriesParams{Type: "decision", By: "user"}, true)
	if err != nil || len(raw) == 0 {
		return nil
	}
	now := time.Now().UTC()
	todosLoaded := false
	lookupTodo := func(id string) (Todo, bool) {
		if id == "" {
			return Todo{}, false
		}
		if !todosLoaded && s.todoDB() != nil {
			todosLoaded = true
			_ = s.ensureTodosLoaded(ctx)
		}
		return s.todoNow(id)
	}
	scoped := entrysources.ScopedUserDecisions(raw, session, projectSlug, main, now, func(id string) (bool, bool, bool) {
		t, ok := lookupTodo(id)
		match := ok && (supervisorOf(t) == session || t.Origin == session || t.DirectionID == session || projectSlug != "" && t.Project == projectSlug)
		return ok, t.DoneAt != nil, match
	}, func(source string) bool { return s.isMain(ctx, source) })
	if len(scoped) == 0 {
		return nil
	}
	return entrysources.DecisionSnapshot(s.recallMemory(ctx, session, scoped).Entries, maxBytes, leaderDecisionsMaxCount, normalizeMemoryLine)
}

func (s *Service) leaderDecisionsSection(ctx context.Context, machine, session string) string {
	if !s.supervisionRoleOf(ctx, session).IsLeader() || !s.ownersPersonal(ctx, machine, session) {
		return ""
	}
	slug, _ := s.leaderBoundProject(ctx, session)
	entries := s.scopedLedgerUserDecisions(ctx, machine, session, false, slug, leaderDecisionsMax)
	if len(entries) == 0 {
		return ""
	}
	d := prompts.StandingMemory{Language: answerLanguage(s.hello(ctx).Locale)}
	for _, e := range entries {
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: e.Text})
	}
	return prompts.RenderLeaderDecisions(d)
}
