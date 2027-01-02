package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/supervisionpolicy"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The policy a supervising conversation's process starts with, which sends carry it and which runtimes take one, moved
// to internal/assistant/task/supervisionpolicy (#7891; the move plan on #19908). This file is the root's side: the
// start's context key and the forwarders under the names the rest of the package calls, the settings row the policy
// reads and the Host adapter.

// supervisionStartup marks a manager-authorized start before its conversation id exists (supervisionpolicy.Startup):
// profile.go, start.go and supervise_background.go put the start's role under it.
type supervisionStartup = supervisionpolicy.Startup

// supervisionPolicyOf is the policy on s. It holds no state, so the root makes one on each use.
func (s *Service) supervisionPolicyOf() *supervisionpolicy.Component {
	return supervisionpolicy.New(&supervisionPolicyHost{s})
}

// runtimeSessionLacksSupervisionPolicy is supervisionpolicy.RuntimeLacks.
func runtimeSessionLacksSupervisionPolicy(c proto.Session) bool {
	return supervisionpolicy.RuntimeLacks(c)
}

func (s *Service) runtimeWithSupervisionPolicy(ctx context.Context, machine, id string) bool {
	return s.supervisionPolicyOf().RuntimeWith(ctx, machine, id)
}

func (s *Service) runtimeWithoutSupervisionPolicy(ctx context.Context, machine, id string) bool {
	return s.supervisionPolicyOf().RuntimeWithout(ctx, machine, id)
}

func (s *Service) supervisionInstructions(ctx context.Context, machine, id string) (string, error) {
	return s.supervisionPolicyOf().Instructions(ctx, machine, id)
}

func (s *Service) putSupervisionInstructions(ctx context.Context, machine, id string, p map[string]any) error {
	cfg := s.settings(ctx)
	if err := s.supervisionPolicyOf().PutInstructions(ctx, machine, id, p, nil, string(cfg.Tools.CodeMode())); err != nil {
		return err
	}
	return s.startingAssistants.Profiles().ApplySendParams(ctx, s.store(), s.canonical(machine), id, p,
		s.nodeAnnounced(machine, nodeproto.AssistantSystemPrompt), s.sameMachine, s.queryStartOpStatus)
}

func (s *Service) toneSessionBlock(ctx context.Context, machine, id string, p map[string]any, placed bool) (block, owner string, carries, ownerCleared bool) {
	return s.supervisionPolicyOf().ToneSessionBlock(ctx, machine, id, p, placed)
}

func (v Settings) SupMain() string                               { return v.Main }
func (v Settings) SupMainMachine() string                        { return v.mainRouteMachine() }
func (v Settings) SupMachine() string                            { return v.MachineID }
func (v Settings) SupBackground() string                         { return v.BackgroundSupervisor }
func (v Settings) SupBackgroundMachine() string                  { return v.BackgroundSupervisorMachineID }
func (v Settings) SupPolicyFor(role supervisionrole.Role) string { return v.supervisionPolicyFor(role) }

// supervisionPolicyHost is the policy's Host, forwarding to the Service; the compiler writes the adapters.
type supervisionPolicyHost struct{ s *Service }

func (h *supervisionPolicyHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.s.session(ctx, machine, id)
}
func (h *supervisionPolicyHost) Settings(ctx context.Context) supervisionpolicy.Settings {
	return h.s.settings(ctx)
}
func (h *supervisionPolicyHost) SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	return h.s.supervisionRoleOf(ctx, id)
}

func (h *supervisionPolicyHost) SideFacts(ctx context.Context, _ string, id string) (bool, bool, error) {
	s := h.s
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, false, err
	}
	if s.book().HasOpenSupervised(id) {
		return true, false, nil
	}
	return false, s.hasActiveConversationNotes(ctx, id), nil
}

func (h *supervisionPolicyHost) SameMachine(a, b string) bool { return h.s.sameMachine(a, b) }

func (h *supervisionPolicyHost) DirectionTarget(ctx context.Context, cfg supervisionpolicy.Settings, id string) (machine string, directOn bool) {
	var snap Settings
	if v, ok := cfg.(Settings); ok {
		snap = v
	} else {
		snap = h.s.settings(ctx)
	}
	return h.s.directionMachine(ctx, snap, id), h.s.leaderDirectOn(ctx, id)
}

func (h *supervisionPolicyHost) BackgroundRole(ctx context.Context, machine, id string) (session, caller bool) {
	return h.s.isBackgroundSession(ctx, id), h.s.isBackgroundCallerOn(ctx, machine, id)
}

func (h *supervisionPolicyHost) ConversationIdentity(ctx context.Context, machine, id string) (supervisionpolicy.ConversationIdentity, error) {
	_, guest, gerr := h.s.guestOf(ctx, machine, id)
	o, oerr := h.s.origins().On(ctx, machine, id)
	return supervisionpolicy.NewConversationIdentity(guest, o.Kind(), o.Ref(), o.Extension(), o.Noted(), oerr, h.s.runsScheduledTask(ctx, id)), gerr
}

func (h *supervisionPolicyHost) AgentCallTarget(ctx context.Context, cm, cs, m, sid string) (supervisionpolicy.AgentCallTarget, bool, error) {
	if err := h.s.ensureTodosLoaded(ctx); err != nil {
		return supervisionpolicy.AgentCallTarget{}, false, err
	}
	am, c, err := h.s.findAgentFor(ctx, cm, cs, m, sid, custody.ActionRead())
	if err != nil {
		return supervisionpolicy.AgentCallTarget{}, false, nil
	}
	t, open := h.s.book().ActiveTodo([2]string{am.ID, c.SessionID})
	if !open {
		t, open = h.s.closedTodoOfAgent(am.ID, c.SessionID) // its bool means "found"; Open below reads the ledger
	}
	if !open {
		return supervisionpolicy.AgentCallTarget{}, false, nil
	}
	up, _ := h.s.supervisorAboveTask(ctx, t)
	return supervisionpolicy.NewAgentCallTarget(am.ID, c.SessionID, supervisionpolicy.NewAgentTask(t.ID, t.DoneAt == nil, t.Supervision != nil, todobook.SupervisorOf(t)), h.s.isMainOn(ctx, cm, cs), h.s.backgroundSupervises(ctx, cs, t), h.s.governsSpaceTask(ctx, cs, t), up), true, nil
}

func (h *supervisionPolicyHost) RecordSupervisionRole(ctx context.Context, machine, id string, role supervisionrole.Role) error {
	return h.s.directions().RecordRole(ctx, machine, id, role)
}

func (h *supervisionPolicyHost) WorkingSupervisionRole(ctx context.Context, machine, id string) (supervisionrole.Role, bool) {
	return h.s.directions().WorkingRole(ctx, machine, id)
}

func (h *supervisionPolicyHost) DirectionNotesForSend(ctx context.Context, id string, idle bool, role supervisionrole.Role) (string, supervisionrole.Role, error) {
	block := ""
	if h.s.isLeader(ctx, id) || h.s.hasActiveConversationNotes(ctx, id) {
		block = prompts.RenderDirectionNotes(h.s.directionPrompt(ctx, id))
	}
	return h.s.directions().NotesInEffect(ctx, id, block, idle, role)
}

// NodeAnnounced asks the physical devices, not the logical ones, which do not promote nodeAnnouncer
// (TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices).
func (h *supervisionPolicyHost) NodeAnnounced(machine, capability string) bool {
	nodes, ok := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, capability)
}

func (h *supervisionPolicyHost) ToneRevision(ctx context.Context) assistantwire.ToneRevision {
	return h.s.tonecards().Revision(ctx)
}

func (h *supervisionPolicyHost) ResolveTone(ctx context.Context, sessionID string, twin bool, v tonecards.Session) (supervisionpolicy.ToneResolution, bool) {
	if sessionID != "" {
		place, first, known, busy := h.s.twinPlace(sessionID, twin)
		if busy {
			return supervisionpolicy.ToneResolution{}, false
		}
		if known {
			v = v.Item(place).First(first)
		}
	}
	block, owner, carries, ownerCleared := h.s.tonecards().SessionBlockCleared(ctx, v)
	return supervisionpolicy.NewToneResolution(block, owner, carries, ownerCleared), true
}

// supervisionPolicy is the guided supervision policy for role: the common policy with only that role's own paragraphs.
func supervisionPolicy(role supervisionrole.Role) string {
	return (Settings{}).supervisionPolicyFor(role)
}

// supervisionPolicyFor returns the supervision policy for role under guided or autonomous orchestration.
func (v Settings) supervisionPolicyFor(role supervisionrole.Role) string {
	return prompts.RenderSupervisionInstructionsFor(v.supervisionParts(role))
}

// supervisionParts is role's policy as v selects it; the direct prompt profile's main conversation gets the pointer to
// its complete policy (prompts.RenderSupervisionPointer), every other role its complete policy.
func (v Settings) supervisionParts(role supervisionrole.Role) prompts.SupervisionParts {
	return prompts.SupervisionParts{
		Direct:           role.IsMain() && v.directPromptOn(),
		Main:             role.IsMain(),
		Leader:           role.IsLeader(),
		Background:       role.IsBackground(),
		StartRemedies:    !role.IsBackground(),
		ModelLed:         v.Permissions.Autonomous(),
		Autonomous:       v.Permissions.Autonomous(),
		TasksKernel:      true,
		OwnerWaits:       set(v.DirectionDecisionsWait),
		LeaderAcceptance: v.SupervisionPrompts.LeaderAcceptance(),
	}
}
