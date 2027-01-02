package assembly

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// UndeliveredPorts are the delivery, supervisor-settle and relay questions the kept owner messages ask of the root
// beyond platform.Base, platform.Routes, and their construction-time collaborators. The exported alias names an
// unexported constructor record, keeping the composition API explicit without adding an exported-field record to the
// domain ratchet.
type UndeliveredPorts = undeliveredPorts

type undeliveredPorts struct {
	ClaimSupervisorSettleLocked func(k undelivered.KeptMessage) func(context.Context)
	ConversationAvailable       func(ctx context.Context, machine string, id string) error
	ConversationDisabled        func(ctx context.Context, machine string, session string) bool
	DrainQueued                 func(machine string, id string)
	MarkSupervisorSettleKept    func(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time)
	MessageParams               func(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error)
	ReapSupervisorSettles       func(now time.Time)
	SettleReaction              func(ctx context.Context, r assistantwire.ConversationSent)
	WithOwnerRelayLater         func(ctx context.Context, machine string, sid string, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error)
}

// NewUndelivered constructs the kept owner messages on the root's narrow ports and construction-time collaborators.
// mu is the Service's book lock, shared with the supervisor's settle book; a nil mu gives the component a lock of its own.
func NewUndelivered(base platform.Base, routes platform.Routes, mu *sync.Mutex, p UndeliveredPorts, opts ...undelivered.Option) *undelivered.Component {
	requirePorts("NewUndelivered",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"ClaimSupervisorSettleLocked", p.ClaimSupervisorSettleLocked != nil},
		portCheck{"ConversationAvailable", p.ConversationAvailable != nil},
		portCheck{"DrainQueued", p.DrainQueued != nil},
		portCheck{"MarkSupervisorSettleKept", p.MarkSupervisorSettleKept != nil},
		portCheck{"MessageParams", p.MessageParams != nil},
		portCheck{"ReapSupervisorSettles", p.ReapSupervisorSettles != nil},
		portCheck{"WithOwnerRelayLater", p.WithOwnerRelayLater != nil},
	)
	return undelivered.New(undeliveredHost{Base: base, Routes: routes, undeliveredPorts: p}, mu, opts...)
}

type undeliveredHost struct {
	platform.Base
	platform.Routes
	undeliveredPorts
}

var _ undelivered.Host = undeliveredHost{}

// conversationDisabledHost is undelivered's optional Health-module gate. The explicit assertion keeps this extra
// method on the assembly adapter even though undelivered.Host itself does not require it.
type conversationDisabledHost interface {
	ConversationDisabled(ctx context.Context, machine, session string) bool
}

var _ conversationDisabledHost = undeliveredHost{}

type reactionSettlerHost interface {
	SettleReaction(ctx context.Context, r assistantwire.ConversationSent)
}

var _ reactionSettlerHost = undeliveredHost{}

func (h undeliveredHost) ClaimSupervisorSettleLocked(k undelivered.KeptMessage) func(context.Context) {
	return h.undeliveredPorts.ClaimSupervisorSettleLocked(k)
}

func (h undeliveredHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.undeliveredPorts.ConversationAvailable(ctx, machine, id)
}

func (h undeliveredHost) ConversationDisabled(ctx context.Context, machine string, session string) bool {
	if h.undeliveredPorts.ConversationDisabled == nil {
		return false
	}
	return h.undeliveredPorts.ConversationDisabled(ctx, machine, session)
}

func (h undeliveredHost) DrainQueued(machine string, id string) {
	h.undeliveredPorts.DrainQueued(machine, id)
}

func (h undeliveredHost) MarkSupervisorSettleKept(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time) {
	h.undeliveredPorts.MarkSupervisorSettleKept(r, clientMsgID, keepBy)
}

func (h undeliveredHost) MessageParams(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error) {
	return h.undeliveredPorts.MessageParams(ctx, p, owner)
}

func (h undeliveredHost) ReapSupervisorSettles(now time.Time) {
	h.undeliveredPorts.ReapSupervisorSettles(now)
}

func (h undeliveredHost) SettleReaction(ctx context.Context, r assistantwire.ConversationSent) {
	if h.undeliveredPorts.SettleReaction != nil {
		h.undeliveredPorts.SettleReaction(ctx, r)
	}
}

func (h undeliveredHost) WithOwnerRelayLater(ctx context.Context, machine string, sid string, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error) {
	return h.undeliveredPorts.WithOwnerRelayLater(ctx, machine, sid, clientMsgID, p, allowNewCarry)
}

// RegisterUndelivered registers the retry, delete and stop-and-send routes and the delivery loop through the kernel.
func RegisterUndelivered(reg *seam.Registry, component *undelivered.Component) {
	reg.Register(undeliveredModule{component: component})
}

type undeliveredModule struct{ component *undelivered.Component }

func (m undeliveredModule) Name() seam.ModuleName { return seam.NewModuleName("undelivered") }

func (m undeliveredModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Loop(seam.NewLoopName("undelivered"), m.component.Loop)
}
