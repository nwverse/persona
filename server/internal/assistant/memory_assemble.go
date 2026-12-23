package assistant

import (
	"context"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memorylab"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory assembler (#13532, docs/assistant/health.md "Memory by scene"): scope and usage select ledger and extension entries for standing, recall, hand-off and Inbox; memoryEntryUses/memoryExtensionUses classify sources.
func recallMode() entrysources.RecallMode { return entrysources.RecallModeFromEnvironment(os.Getenv) }
func (s *Service) recallPortOrDefault() entrysources.RecallPort {
	var generation func() uint64
	if cache, ok := s.memoryExtension.(*memoryExtensionCache); ok {
		generation = cache.r.MemorySourcesGeneration
	}
	return entrysources.NewRecallPort(s.memoryEntriesFor, s.recallExtension, generation, s.selectRecall, s.logf)
}
func (s *Service) recallAssembly(ctx context.Context, f assembleFor, p proto.AssistantEntriesParams, personal bool, sources *entrysources.RecallSources, legacy *entrysources.RecallResult) (assembled, error) {
	result, err := entrysources.Assemble(ctx, s.recallPortOrDefault(), entrysources.SceneFor(f.Role, f.MemoryRole, f.taskContext), memoryAssembly(f), p, personal, sources, legacy)
	return assembled{Entries: result.Entries(), Sensitive: result.SensitiveIDs(), AgentNotes: result.AgentNotes()}, err
}

type assembleFor struct {
	Scene             memoryapp.Scene
	Role              int
	Space             string
	SpaceKnown        bool
	Topic             []string
	TopicKnown        bool
	Query             string
	ExtensionStanding int
	MemoryCheck       bool
	MemoryPlace       [4]string
	MemoryMain        bool
	MemoryRole        string
	MemoryNow         time.Time
	MemoryLang        string
	MemoryTodoClosed  func(string) bool
	renderStanding    bool
	handoffRules      bool
	taskContext       bool
}

type assembled struct {
	Entries    []proto.AssistantEntry
	Sensitive  []string
	AgentNotes entrysources.RecallAgentNotes
	project    string
}

func memoryAssembly(f assembleFor) memoryapp.Assembly {
	return memoryapp.NewAssembly(f.Scene, int(f.Role), f.Query).WithSource(f.Space, f.SpaceKnown, f.Topic, f.TopicKnown).
		WithMemory(f.MemoryCheck, f.MemoryPlace, f.MemoryMain, f.MemoryRole, f.MemoryNow, f.MemoryLang, f.MemoryTodoClosed).WithBudget(f.ExtensionStanding, f.renderStanding).WithHandoffRules(f.handoffRules)
}
func memoryUsage(info infoUse, sc scene) usageRule { return usage(info, sc, extensionGrant{}) }
func assembleEntries(entries []proto.AssistantEntry, f assembleFor, info func(proto.AssistantEntry) infoUse) assembled {
	entries, sensitive := memoryapp.SelectEntries(entries, memoryAssembly(f), info, memoryUsage)
	return assembled{Entries: entries, Sensitive: sensitive}
}
func (s *Service) memoryEntriesFor(ctx context.Context, p proto.AssistantEntriesParams, personal bool) ([]proto.AssistantEntry, error) {
	return memoryapp.ReadEntries(ctx, s.memoryEntrySrc(), p, personal)
}

// assembleMemory reads the selected ledger and extension entries (standing-only for that scene) and assembles them.
func (s *Service) assembleMemory(ctx context.Context, f assembleFor, p proto.AssistantEntriesParams, personal bool) (assembled, error) {
	mode := recallMode()
	if mode == entrysources.RecallUnified() {
		return s.recallAssembly(ctx, f, p, personal, nil, nil)
	}
	entries, err := s.memoryEntriesFor(ctx, p, personal)
	ext := s.queryExtensionBatch(ctx, f.Scene, s.memoryExtensionEntries(ctx, personal), personal)
	return s.assembleMemorySources(ctx, f, entries, ext, personal, mode), err
}

func (s *Service) assembleMemorySources(ctx context.Context, f assembleFor, entries []proto.AssistantEntry, ext memoryExtensionBatch, personal bool, mode entrysources.RecallMode, notes ...entrysources.RecallAgentNotes) (a assembled) {
	if mode == entrysources.RecallUnified() {
		sources := recallSources(entries, ext)
		if len(notes) > 0 {
			sources = sources.WithAgentNotes(notes[0])
		}
		result, err := s.recallAssembly(ctx, f, proto.AssistantEntriesParams{}, personal, &sources, nil)
		if err != nil {
			s.logf("memory: unified recall failed")
		}
		return result
	}
	batch := ext
	if f.Role == memoryapp.RoleStanding {
		ext = ext.standingOnly()
	}
	if f.Role == memoryapp.RoleStanding || f.handoffRules {
		f.ExtensionStanding = ext.standingBudget(s.memoryExtensionStandingBytes(ctx))
	}
	all, info := s.memorySources(ctx, entries, ext, f)
	if f.handoffRules {
		a.Entries, a.Sensitive = memoryapp.SelectHandoff(all, ext.Entries, memoryAssembly(f), info, memoryUsage)
	} else {
		a = assembleEntries(all, f, info)
	}
	if mode == entrysources.RecallShadow() {
		sources := recallSources(entries, batch)
		if len(notes) > 0 {
			sources = sources.WithAgentNotes(notes[0])
		}
		legacy := entrysources.NewRecallResult(a.Entries, a.Sensitive)
		shadow, err := s.recallAssembly(ctx, f, proto.AssistantEntriesParams{}, personal, &sources, &legacy)
		if err != nil {
			s.logf("memory: shadow recall request rejected")
		} else {
			a.AgentNotes = shadow.AgentNotes
		}
	}
	return a
}

func (s *Service) assembleForConversation(ctx context.Context, sid string, r int) assembleFor {
	space, known := s.conversationSpace(ctx, sid)
	current, query := memoryapp.Turn(ctx)
	if current != "" {
		space, known = current, true
	}
	u := s.conversationUse(ctx, sid)
	f := assembleFor{Role: r, Query: query, Space: space, SpaceKnown: known, Topic: u.Categories, TopicKnown: u.Known}
	s.checkMemoryApplicability(ctx, &f, sid, "", "", space)
	return f
}

func (s *Service) memoryApplicabilityOn(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && v.MemoryApplicability != nil && *v.MemoryApplicability
}
func (s *Service) memoryHandoffStandingOn(ctx context.Context) bool {
	v, _ := s.settingsLastGood(ctx)
	return v.MemoryHandoffStanding != nil && *v.MemoryHandoffStanding
}

func (s *Service) checkMemoryApplicability(ctx context.Context, f *assembleFor, session, role, project string, space ...string) {
	check := s.memoryApplicabilityOn(ctx)
	task, taskContext, _ := s.taskConversationOf(ctx, "", session)
	if taskContext {
		check = true
		if role == "" {
			role = "worker"
		}
		if project == "" {
			project = task.Project
		}
	}
	physical := session
	if session != "" {
		session = s.logicalSessionRoot(ctx, session)
	}
	if role == "" {
		switch {
		case s.isMain(ctx, session):
			role = "main"
		case s.supervisionRoleOf(ctx, session).IsLeader():
			role = "leader"
		case s.isBackgroundSession(ctx, session):
			role = "background"
		}
	}
	sp := ""
	if len(space) > 0 {
		sp = space[0]
	} else if session != "" {
		sp, _ = s.conversationSpace(ctx, session)
	}
	if session != physical && session != "" && sp == "" {
		sp, _ = s.conversationSpace(ctx, session)
	}
	if project == "" && role == "leader" && session != "" && sp == "" {
		project, _ = s.leaderBoundProject(ctx, session)
	}
	p := s.spaceProfile(ctx, sp)
	if project != "" {
		p.Projects = []string{project}
	} else if len(p.Projects) > 0 {
		project = p.Projects[0]
	}
	f.Scene = memoryapp.NewScene(sp, p.Domain, p.Projects, p.Assembly).WithQuery(f.Query)
	if taskContext && f.Role == memoryapp.RoleStanding {
		f.Scene = f.Scene.ForTask()
	}
	f.MemoryCheck, f.MemoryMain, f.MemoryRole, f.taskContext = check, role == "main", role, taskContext
	f.MemoryPlace = memoryapp.CurrentPlace(memoryapp.SystemPersona, sp, project, session)
	if taskContext {
		f.MemoryPlace = memoryapp.CurrentPlace(memoryapp.SystemPersona, sp, project, task.ID)
	}
	f.MemoryLang = answerLanguage(s.hello(ctx).Locale)
	if !check {
		return
	}
	f.MemoryNow = time.Now().In(s.location(ctx))
	f.MemoryTodoClosed = func(ref string) bool {
		if ref == "" {
			return false
		}
		st, ok := s.store().(todoStore)
		if !ok {
			return false
		}
		row, err := st.GetTodo(ctx, ref)
		return err == nil && row != nil && row.DoneAt != nil
	}
}

func (s *Service) journalMemory(ctx context.Context, session, role, scene string, entries []proto.AssistantEntry, extra ...string) {
	if len(entries) == 0 {
		return
	}
	taskID := ""
	if len(extra) > 1 {
		taskID = extra[1]
	}
	deliveries := memorylab.RecordTaskInjections(os.Getenv, taskID, scene, entries, time.Now().UTC())
	if !s.memoryApplicabilityOn(ctx) {
		return
	}
	var f assembleFor
	p := ""
	if len(extra) > 0 {
		p = extra[0]
	}
	if session == "" && taskID != "" {
		if st, ok := s.store().(todoStore); ok {
			if row, err := st.GetTodo(ctx, taskID); err == nil && row != nil {
				session = row.Origin
			}
		}
	}
	s.checkMemoryApplicability(ctx, &f, session, role, p)
	st, ok := s.store().(memoryapp.DeliveryStore)
	if !ok {
		return
	}
	err := memoryapp.RecordDeliveries(ctx, st, proto.AssistantMemoryDelivery{
		DeliveredAt: time.Now().UTC(), ConversationID: proto.AssistantMemoryConversationID(session), Actor: proto.AssistantMemoryRole(f.MemoryRole), Scene: scene,
		Space: f.MemoryPlace[memoryapp.PlaceSpace], Project: f.MemoryPlace[memoryapp.PlaceProject],
	}, deliveries)
	if err != nil {
		s.logf("memory: delivery journal: %v", err)
	}
}

func (s *Service) standingMemory(ctx context.Context, sid string) (assembled, error) {
	f := s.assembleForConversation(ctx, sid, memoryapp.RoleStanding)
	return s.assembleMemory(ctx, f, proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}, true)
}

func (s *Service) recallMemory(ctx context.Context, sid string, entries []proto.AssistantEntry) assembled {
	if len(entries) == 0 {
		return assembled{Entries: entries}
	}
	f := s.assembleForConversation(ctx, sid, memoryapp.RoleRecall)
	return s.assembleMemorySources(ctx, f, entries, memoryExtensionBatch{}, true, recallMode())
}

func (s *Service) inboxMemory(ctx context.Context, text string) (assembled, error) {
	f := assembleFor{Role: memoryapp.RoleInbox, Query: text}
	s.checkMemoryApplicability(ctx, &f, "", "background", "")
	return s.assembleMemory(ctx, f, proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}, true)
}
