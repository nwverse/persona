// Package agentswitch moves the owner's running Claude Code agents to another launcher (agent_switch #5973 and
// agents_switch #6008) and queues busy agents until their turn ends.
//
//persona:layer application
package agentswitch

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// OutboundConfirmer asks the owner on the phone before a switch leaves a privacy boundary (*outboundonce.Gate).
type OutboundConfirmer interface {
	Confirm(ctx context.Context, machine, self, tool, words, summary string, input json.RawMessage) (allowed bool, outcome string, err error)
}

// LauncherScopeChecker refuses a managed provider launcher out of a computer's scope (*models.Component).
type LauncherScopeChecker interface {
	LauncherScopeErr(ctx context.Context, machine, launcher string) error
}

// Option configures direct collaborators on Component at construction time.
type Option func(*Component)

// WithOutboundGate wires the outbound confirmation gate directly (*outboundonce.Gate).
func WithOutboundGate(g OutboundConfirmer) Option { return func(c *Component) { c.outbound = g } }

// WithLauncherScope wires the launcher scope checker directly (*models.Component).
func WithLauncherScope(s LauncherScopeChecker) Option { return func(c *Component) { c.scope = s } }

// Host is what agentswitch takes from the assistant root (agent_switch.go): the platform.Base methods it uses,
// fleet lookups and pending cards, task supervision check, and physical node capability readiness.
type Host interface {
	Store() platform.Store
	Logf(format string, args ...any)
	Call(ctx context.Context, device, method string, params, out any) error
	Hello(ctx context.Context) assistantwire.Hello
	DeviceList(ctx context.Context) []assistantwire.Device
	Sessions(ctx context.Context, machine string) ([]proto.Session, error)
	FindAgent(ctx context.Context, machine, id string) (assistantwire.Device, proto.Session, error)
	DecoratedSession(machine, sid string) (proto.Session, bool)
	PendingInteractions() []proto.Interaction
	SupervisedElsewhere(ctx context.Context, self string, am assistantwire.Device, c proto.Session) (bool, error)
	NodeReady(id, capability string) (connected, announced bool)
}

// Component is the agents switch on its queue. It holds no state of its own, so the root makes one on each use.
type Component struct {
	host     Host
	q        *Queue
	outbound OutboundConfirmer
	scope    LauncherScopeChecker
}

// New returns the agents switch on h, keeping its queued switches in q.
func New(h Host, q *Queue, opts ...Option) *Component {
	c := &Component{host: h, q: q}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
