package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/memoryread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) memoryRecordRoutes() {
	host := memoryread.NewRecordHost(s.entries(), s.backgroundComponents.memoryProvenance, s.knowledge,
		s.memoryTracks, s.memory, s.session, knowledge.ChangeProjectLesson,
		s.canonical, s.notedRefSpaces, s.visibleMemoryTaskIDs)
	memoryread.RegisterRecordRoutes(s.handle, host)
}

func (s *Service) memoryTracks(ctx context.Context) []memoryread.Track {
	tracks := s.tracks(ctx)
	out := make([]memoryread.Track, 0, len(tracks))
	for _, t := range tracks {
		out = append(out, memoryread.NewTrack(t.Slug, t.Title, t.Archived))
	}
	return out
}

func (s *Service) visibleMemoryTaskIDs(ctx context.Context, ids []string) []wireids.TodoID {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	verdicts := s.todoVerdictsFor(ctx, ids, nil, nil, workerOutcomeBlocked)
	var visible []wireids.TodoID
	for _, id := range ids {
		if verdict, ok := verdicts[id]; id != "" && ok && verdict == todoShown {
			visible = append(visible, wireids.TodoID(id))
		}
	}
	return visible
}

func (s *Service) extensionMemory(ctx context.Context, p assistantwire.AssistantMemoryParams) (assistantwire.AssistantMemoryResult, error) {
	return memoryread.NewExtensionReader(s.memorySpaces, s.extensionHides, s.memory, memoryCallError, s.logf).ExtensionMemory(ctx, p)
}

func (s *Service) memorySpaces(ctx context.Context) []string {
	return memoryread.ExtensionSpaceIDs(s.memoryTracks(ctx))
}

// memoryCallError codes what reaching the assistant's memory failed on as the conversations' calls code it: no
// assistant computer, or one not connected, is machine_offline.
func memoryCallError(err error) error {
	switch {
	case errors.Is(err, errNoAssistantMachine):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not set up"}
	case errors.Is(err, errMemoryMachineOffline):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not connected"}
	}
	return conversationsCallError(err)
}

// errMemoryMachineOffline means the assistant's computer has not reported its home yet.
var errMemoryMachineOffline = errors.New("assistant machine is offline")

// memoryDreams gets memory dreaming on first use, including for a Service a test builds as a literal, so its loop,
// routes and recovery share in-flight operation tracking.
func (s *Service) memoryDreams() *memorydream.Component {
	if c := s.backgroundComponents.memoryDream.Load(); c != nil {
		return c
	}
	c := assembly.NewMemoryDream(s, s, assembly.MemoryDreamPorts{
		Binding: func(ctx context.Context) memorydream.Binding {
			v, ok := s.savedSettings(ctx)
			cfg := s.effective(ctx, v)
			return memorydream.NewBinding(cfg.MachineID, cfg.Main, ok && s.memoryDreamingOn(ctx, cfg), func(ctx context.Context) string {
				return s.confirmedMainMachine(ctx, cfg)
			}).WithLeaderSources(s.supervisors(ctx), s.directionMachineNow).
				WithManagerID(s.id).
				WithExecution(s.sameMachine, s.schedule().SessionBusy, s.spaceCwd)
		},
		ConversationAvailable:   s.conversationAvailable,
		ConversationIDAvailable: s.conversationIDAvailable,
		ConversationRowSpace: func(ctx context.Context, row proto.Session) (string, bool) {
			return s.logicalHistory().ConversationRowSpace(ctx, row)
		},
		HasBotInboxItem:  s.ownerStyleHasBotInboxItem,
		HistorySession:   s.historySession,
		HoldDeletes:      s.conversationGuard.HoldRead,
		InboxConfigFresh: s.inboxConfigFresh,
		IsAssistantRow:   s.isAssistantRow,
		JustMeNow:        s.justMeNow,
		KBWriteAllowed:   s.memoryDreamStyleKBWriteAllowed,
		Knowledge:        func() *knowledge.Component { return s.knowledge },
		LogicalIndex: func() (map[[2]string]*db.LogicalConversation, error) {
			_, rows, err := s.logicalHistory().ReadLogicalIndex(false)
			return rows, err
		},
		Models:               s.models,
		OriginBlocked:        s.checkDreamStyleOriginBlocked,
		OwnerStyle:           s.ownerstyle,
		PhysicalLogicalIndex: s.physicalLogicalIndex,
		QueryInboxConfig:     s.queryInboxConfig,
		ReadNotedSpaces:      s.readNotedSpaces,
		ShadowedAssistant: func(ctx context.Context, machine, id string) bool {
			return s.isShadowedAssistant(s.settings(ctx), machine, id)
		},
	})
	if s.backgroundComponents.memoryDream.CompareAndSwap(nil, c) {
		return c
	}
	return s.backgroundComponents.memoryDream.Load()
}

// reflectSkill resolves the current importable skill proposal through the same retained history as the memory UI.
func (s *Service) reflectSkill(ctx context.Context, project, proposal string) (assistantwire.MemoryReflectProposal, error) {
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil || e.Store == nil {
		return assistantwire.MemoryReflectProposal{}, memorydream.ErrUnavailable
	}
	p, ok, err := e.Store.ProjectStrict(project)
	if err != nil || !ok || p.Slug != project || p.Status == "merged" || p.Status == "ignored" {
		return assistantwire.MemoryReflectProposal{}, memorydream.ErrProposalMissing
	}
	history, err := e.ProjectMemoryHistory(project)
	if err != nil {
		return assistantwire.MemoryReflectProposal{}, err
	}
	for _, candidate := range memorydream.ProjectProposals(project, history, time.Now()) {
		if string(candidate.ID) == proposal && candidate.Kind == assistantwire.MemoryReflectProposalKindSkill && candidate.Status == assistantwire.MemoryReflectProposalStatusPending && candidate.Sop != nil && memorydream.ValidProcedure(candidate.Sop.Procedure) {
			return candidate, nil
		}
	}
	return assistantwire.MemoryReflectProposal{}, errors.New("skill proposal is no longer current")
}

// memoryDreamingOn says whether memory dreaming is on in settings v: a saved choice wins over the manager's default,
// which is false unless configured.
func (s *Service) memoryDreamingOn(ctx context.Context, v Settings) bool {
	if v.MemoryDreaming != nil {
		return *v.MemoryDreaming
	}
	return s.hello(ctx).Assistant.MemoryDreaming
}

// reflectAutomaticOn requires a readable current owner choice. Manual reads and edits use their own gates.
func (s *Service) reflectAutomaticOn(ctx context.Context) bool {
	v, ok := s.savedSettings(ctx)
	return ok && s.memoryDreamingOn(ctx, v) && !s.hello(ctx).Assistant.Standby
}
