package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/memoryread"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// memoryRead is what an extension granted assistant.memory.read reads of the assistant's memory (#7891,
// internal/assistant/memoryread). It holds no state, so the root makes one on each use. The spaces an extension may
// be shown, the memory call on the assistant's computer and the codes of its failures stay here, behind its Host.
func (s *Service) memoryRead() *memoryread.Component { return memoryread.New(&memoryReadHost{s}) }

// extensionMemory answers assistant.memory (conversations_rpc.go).
func (s *Service) extensionMemory(ctx context.Context, p assistantwire.AssistantMemoryParams) (assistantwire.AssistantMemoryResult, error) {
	return s.memoryRead().ExtensionMemory(ctx, p)
}

// memoryReadHost is the memory read's Host: the Service it forwards to, held in a field so that the compiler writes
// the adapter no wrapper for each of the Service's methods.
type memoryReadHost struct{ s *Service }

func (h *memoryReadHost) MemorySpaces(ctx context.Context) []string { return h.s.memorySpaces(ctx) }
func (h *memoryReadHost) ExtensionHides(ctx context.Context, space string) bool {
	return h.s.extensionHides(ctx, space)
}
func (h *memoryReadHost) Memory(ctx context.Context, op map[string]any, out any) error {
	return h.s.memory(ctx, op, out)
}
func (h *memoryReadHost) CallError(err error) error       { return memoryCallError(err) }
func (h *memoryReadHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// memorySpaces are the tracks whose memory an extension may be shown, the main track first.
func (s *Service) memorySpaces(ctx context.Context) []string {
	out := []string{""}
	for _, e := range s.tracks(ctx) {
		if e.Slug != "" {
			out = append(out, e.Slug)
		}
	}
	return out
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

// errMemoryMachineOffline: the assistant's computer has not reported its home yet, so its memory cannot be found.
var errMemoryMachineOffline = errors.New("assistant machine is offline")

// memoryDreams gets memory dreaming on first use, including for a Service a test builds as a literal, so its loop,
// routes and recovery share in-flight operation tracking.
func (s *Service) memoryDreams() *memorydream.Component {
	if c := s.backgroundComponents.memoryDream.Load(); c != nil {
		return c
	}
	c := assembly.NewMemoryDream(s, s, assembly.MemoryDreamPorts{
		Binding: func(ctx context.Context) memorydream.Binding {
			cfg := s.settings(ctx)
			return memorydream.NewBinding(cfg.MachineID, cfg.Main, s.memoryDreamingOn(ctx, cfg), func(ctx context.Context) string {
				return s.confirmedMainMachine(ctx, cfg)
			}).WithLeaderSources(s.supervisors(ctx), s.directionMachineNow).
				WithManagerID(s.id).
				WithMachineIdentity(s.canonical, func(ctx context.Context) (string, string, func(string) string) {
					cfg := s.settings(ctx)
					return cfg.MachineID, cfg.mainRouteMachine(), func(session string) string {
						return s.directionMachine(ctx, cfg, session)
					}
				}).
				WithExecution(s.sameMachine, s.schedule().SessionBusy, s.spaceCwd)
		},
		ConversationAvailable: func(ctx context.Context, machine, id string) (error, bool) {
			return s.memoryDreamConversationAvailable(ctx, machine, id)
		},
		HistorySession: s.memoryDreamHistorySession,
		KBWriteFacts:   s.memoryDreamKBWriteFacts,
		OriginSpace:    s.memoryDreamOriginSpace,
	}, memorydream.WithCollaborators(
		func() *knowledge.Component { return s.knowledge },
		s.models,
		s.ownerstyle,
		s.logicalHistory,
		s.inboxAccess,
		s.meetingHooks,
		s.conversationGuard.HoldRead,
	), memorydream.WithOriginCollaborators(
		s.origins,
		s.meetingSession,
		&s.infoTagWaiting,
		&s.convSpaces.known,
		&s.convSpaces.mu,
		func(ctx context.Context, machine, session string) (string, bool, error) {
			del, found, err := s.deletedConversation(ctx, machine, session)
			return del.Space, found, err
		},
		s.ensureTodosLoaded,
		s.book,
		s.inboxConfigFresh,
		s.queryInboxConfig,
	))
	if s.backgroundComponents.memoryDream.CompareAndSwap(nil, c) {
		return c
	}
	return s.backgroundComponents.memoryDream.Load()
}

// memoryDreamingOn says whether memory dreaming is on in settings v: a saved choice wins over manager.json's
// assistant.memory_dreaming, which defaults to true unless explicitly set to false.
func (s *Service) memoryDreamingOn(ctx context.Context, v Settings) bool {
	if v.MemoryDreaming != nil {
		return *v.MemoryDreaming
	}
	return !s.hello(ctx).Assistant.MemoryDreamingOff
}

// What the memory dreaming's origin gate and knowledge-base write gate read from the rest of the assistant. The
// composition of those facts is the component's own (memorydream/origin.go); these methods only read the other
// owners' state and keep their fail-closed errors.

func (s *Service) memoryDreamConversationAvailable(ctx context.Context, machine, id string) (error, bool) {
	if machine == "" {
		return s.conversationIDAvailable(ctx, id), false
	}
	if err := s.conversationAvailable(ctx, machine, id); err != nil {
		return err, false
	}
	return nil, s.isShadowedAssistant(s.settings(ctx), machine, id)
}

func (s *Service) memoryDreamHistorySession(ctx context.Context, machine, sid string) (proto.Session, bool, bool) {
	row, ok := s.historySession(ctx, machine, sid)
	if !ok {
		return proto.Session{}, false, false
	}
	return row, s.isAssistantRow(row), true
}

func (s *Service) memoryDreamOriginSpace(ctx context.Context, session string, direction func(string) string) (string, string, string) {
	if sp, _ := s.selfSpace(ctx, session); sp != "" {
		return sp, "", ""
	}
	dirMach := direction(session)
	return "", s.callerCwd(ctx, dirMach, session), dirMach
}

// memoryDreamKBWriteFacts reads the information policy for the style gate. A pending tag or a non-empty session
// space ends before the text is tagged, exactly as the old ordered check did.
func (s *Service) memoryDreamKBWriteFacts(ctx context.Context, text, session string) (bool, bool, bool, bool, string) {
	if session != "" && s.infoTagWaiting.Has(session) {
		return false, false, false, true, ""
	}
	if session != "" {
		if space, _ := s.selfSpace(ctx, session); space != "" {
			return false, false, false, false, space
		}
	}
	info, tagState := s.exitUseTagged(ctx, text, "", "")
	pol := usageTables.PolicyOf(info)
	return pol.DeniesKBWrite(), pol.Redacts(), tagState == privacy.TagTimedOut(), false, ""
}
