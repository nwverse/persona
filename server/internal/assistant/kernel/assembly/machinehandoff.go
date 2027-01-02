package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/machinehandoff"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// MachineHandoffPorts are the fleet, feed and to-do-handoff questions the machine handoff asks of the root beyond
// platform.Base, platform.Routes, platform.SessionLookup, and its construction-time collaborators. The exported alias
// names an unexported constructor record, keeping the composition API explicit without adding an exported-field record
// to the domain ratchet.
type MachineHandoffPorts = machineHandoffPorts

type machineHandoffPorts struct {
	SameMachine       func(a, b string) bool
	AppendFeedItem    func(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error)
	BroadcastFeedItem func(ctx context.Context, conversation string, item assistantwire.FeedItem)
	EnsureTodosLoaded func(ctx context.Context) error
	HandoffTodo       func(machine, session string) (id, title string, ok bool)
	HandoffByOp       func(ctx context.Context, todoID, operationID string) (*assistantwire.TodoContextHandoff, error)
	ExecuteHandoff    func(ctx context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error)
}

// NewMachineHandoff constructs the stateless machine handoff on the root's narrow ports and wired collaborators.
func NewMachineHandoff(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, p MachineHandoffPorts, opts ...machinehandoff.Option) *machinehandoff.Component {
	requirePorts("NewMachineHandoff",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"SessionLookup", sessions != nil},
		portCheck{"SameMachine", p.SameMachine != nil},
		portCheck{"AppendFeedItem", p.AppendFeedItem != nil},
		portCheck{"BroadcastFeedItem", p.BroadcastFeedItem != nil},
		portCheck{"EnsureTodosLoaded", p.EnsureTodosLoaded != nil},
		portCheck{"HandoffTodo", p.HandoffTodo != nil},
		portCheck{"HandoffByOp", p.HandoffByOp != nil},
		portCheck{"ExecuteHandoff", p.ExecuteHandoff != nil},
	)
	return machinehandoff.New(machineHandoffHost{Base: base, Routes: routes, SessionLookup: sessions, machineHandoffPorts: p}, opts...)
}

type machineHandoffHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	machineHandoffPorts
}

var _ machinehandoff.Host = machineHandoffHost{}

func (h machineHandoffHost) SameMachine(a, b string) bool {
	return h.machineHandoffPorts.SameMachine(a, b)
}

func (h machineHandoffHost) AppendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error) {
	return h.machineHandoffPorts.AppendFeedItem(ctx, id, once, conversation, kind, ref, body, at)
}

func (h machineHandoffHost) BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem) {
	h.machineHandoffPorts.BroadcastFeedItem(ctx, conversation, item)
}

func (h machineHandoffHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.machineHandoffPorts.EnsureTodosLoaded(ctx)
}

func (h machineHandoffHost) HandoffTodo(machine, session string) (id, title string, ok bool) {
	return h.machineHandoffPorts.HandoffTodo(machine, session)
}

func (h machineHandoffHost) HandoffByOp(ctx context.Context, todoID, operationID string) (*assistantwire.TodoContextHandoff, error) {
	return h.machineHandoffPorts.HandoffByOp(ctx, todoID, operationID)
}

func (h machineHandoffHost) ExecuteHandoff(ctx context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error) {
	return h.machineHandoffPorts.ExecuteHandoff(ctx, todoID, opID, target, source)
}
