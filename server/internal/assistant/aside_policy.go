package assistant

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/aside"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Side chats keep their own history and use their source conversation's authority for Persona tools. Task origins,
// supervision, Agent answers and owner approvals therefore belong to one conversation. The default read-only
// behavior is an instruction to the model, with the source's ordinary permission checks.

// Autonomous orchestration checks still distinguish a direct side caller from verified source authority.
func (s *Service) isAsideModelCall(ctx context.Context, machine, session, originHint string) bool {
	if originHint == conversationhistory.OriginAside || toolSetOf(ctx) == "aside" {
		return true
	}
	_, side, known, _ := s.asideParent(ctx, machine, session)
	return side || !known
}

// asideParent is the conversation side chat id was opened from (its origin_ref), when id is one.
func (s *Service) asideParent(ctx context.Context, machine, id string) (parent string, side, known, recorded bool) {
	if id == "" {
		return "", false, true, false
	}
	o, known := s.origins().Of(ctx, id)
	if !o.Is(conversationhistory.OriginAside) || machine != "" && !o.OnMachine(machine, s.sameMachine) {
		return "", false, known, o.Noted()
	}
	return o.Ref(), true, true, true
}

// isAside: conversation id is a side chat as far as the book tells (false while it cannot be read; the tool policy
// above treats that case on its own).
func (s *Service) isAside(ctx context.Context, id string) bool {
	_, side, _, _ := s.asideParent(ctx, "", id)
	return side
}

// asideAuthority uses only the manager's recorded source, never a parent supplied by the model. Unregistered sides
// and unreadable origins wait for recovery instead of acting as independent assistants (aside.NewPolicySource).
func (s *Service) asideAuthority(ctx context.Context, machine, session, originHint string) (string, bool, error) {
	parent, side, known, recorded := s.asideParent(ctx, machine, session)
	startParent, startKnown := s.startingAssistants.Aside(s.canonical(machine), recorded)
	check := firstNonEmpty(parent, startParent)
	var parentAside, parentReadable bool
	if check != "" {
		_, parentAside, parentReadable, _ = s.asideParent(ctx, machine, check)
	}
	return aside.NewPolicySource(session, parent, side, known, recorded, parentAside, parentReadable, startParent, startKnown).
		Resolve(originHint == conversationhistory.OriginAside || toolSetOf(ctx) == "aside", i18n.Err("assistant-aside.source_unverified"),
			func(p string) error { return s.conversationAvailable(ctx, machine, p) })
}

// toolCallerKey carries the conversation a model's tool call came from (Tool), for what is made deep inside a tool to
// say who asked for it. The hub's own calls of a tool (runTool) carry none.
type toolCallerKey struct{}

type toolCaller struct{ machine, conversation string }

func withToolCaller(ctx context.Context, machine, conversation string) context.Context {
	return context.WithValue(ctx, toolCallerKey{}, toolCaller{machine, conversation})
}

type asideCallerKey struct{}

type asideCallerRef struct{ session, source string }

// asideSourceContext preserves the exact live permission proof and the side where the owner actually requested work.
func asideSourceContext(ctx context.Context, side, parent, name string, args json.RawMessage) context.Context {
	ctx = aside.BindSourcePermission(ctx, side, parent, name, args)
	ctx = context.WithValue(ctx, toolSetKey{}, "")
	return context.WithValue(ctx, asideCallerKey{}, asideCallerRef{session: side, source: parent})
}

// The side chats' routes and their opening are internal/assistant/aside's: the Service holds the component in
// asideComp, and asideHost below is its Host. The side chats' authority above and the origin book stay here.

// DeviceAssistantAside is the node's side chat call (internal/assistant/aside), which logicalCall names.
const DeviceAssistantAside = aside.DeviceAssistantAside

// asideRef is the Service field that holds the side chats (Service.asideComp).
type asideRef = atomic.Pointer[aside.Component]

// asides is the Service's side chats: made at their first use (New's routes), a Service a test builds as a literal
// too.
func (s *Service) asides() *aside.Component {
	if c := s.asideComp.Load(); c != nil {
		return c
	}
	s.asideComp.CompareAndSwap(nil, aside.New(asideHost{s, s, s}, aside.WithCollaborators(
		func() *meetingbook.Port { p := s.guestBook(); return &p },
		s.origins,
		s.sameMachine,
		s.publishSoon,
		func() aside.NodeAnnouncer {
			nodes, _ := s.logicalHistory().PhysicalDevices().(aside.NodeAnnouncer)
			return nodes
		},
	)))
	return s.asideComp.Load()
}

// asideHost is the side chats' Host: the Service it forwards to, held in a field (platform_host.go says why). Each
// method reads the Service when it is called, never when the component is made.
type asideHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ aside.Host = asideHost{}

// DirectionMachine reads the settings at each call, so Settings stays out of the Host.
func (h asideHost) DirectionMachine(ctx context.Context, id string) string {
	return h.s.directionMachine(ctx, h.s.settings(ctx), id)
}
func (h asideHost) GuestOrVisitor(ctx context.Context, machine, id string) (bool, error) {
	_, guest, err := h.s.guestOf(ctx, machine, id)
	return guest || h.s.visitor(ctx, machine, id) != "", err
}
func (h asideHost) IsBackground(ctx context.Context, id string) bool {
	return h.s.isBackground(ctx, id)
}
func (h asideHost) Start(ctx context.Context, p StartParams) (proto.Session, error) {
	return h.s.Start(ctx, p)
}
