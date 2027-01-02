package undelivered

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type hostDeps struct {
	Host
	computersOf       func() ports.Devices
	hubOf             func() ports.Hub
	relaysOf          func() *relay.Ledger
	humanSends        *sharedelegation.HumanSends
	shareTurns        *sharedelegation.Book
	logicalOf         func() *logicalhistory.Component
	logicalResolveFn  func(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	logicalOwnerActFn func(w http.ResponseWriter, r *http.Request, sid, mid string, retry bool) bool
	logicalSwitchFn   func(ctx context.Context, machine, id string) bool
}

// WithCollaborators wires independent Core collaborators directly onto Component. Any nil or nil-returning
// collaborator fails closed (nil computers/relays/logicalhistory/humanSends degrade safely without panicking, and a
// nil hub fails closed on credential-revocation checks so kept messages with a CredentialID are not delivered without
// verifying revocation).
func WithCollaborators(
	computers func() ports.Devices,
	hub func() ports.Hub,
	relays func() *relay.Ledger,
	humanSends *sharedelegation.HumanSends,
	shareTurns *sharedelegation.Book,
	logical func() *logicalhistory.Component,
) Option {
	return func(c *Component) {
		c.host.computersOf = computers
		c.host.hubOf = hub
		c.host.relaysOf = relays
		c.host.humanSends = humanSends
		c.host.shareTurns = shareTurns
		c.host.logicalOf = logical
	}
}

func (c *Component) appLang(ctx context.Context, lang string) i18n.Lang {
	return i18n.Lang(lang).Or(c.host.Lang(ctx))
}

func (c *Component) computers() ports.Devices {
	if c.host.computersOf == nil {
		return nil
	}
	return c.host.computersOf()
}

func (c *Component) hub() ports.Hub {
	if c.host.hubOf == nil {
		return nil
	}
	return c.host.hubOf()
}

func (c *Component) forgetOwnerRelayLater(ctx context.Context, sid, clientMsgID string) {
	if c.host.relaysOf == nil {
		return
	}
	if r := c.host.relaysOf(); r != nil {
		r.ForgetOwner(ctx, sid, clientMsgID)
	}
}

func (c *Component) relayLaterOwnerOutcome(ctx context.Context, sid, clientMsgID string, delivered bool) {
	if c.host.relaysOf == nil {
		return
	}
	if r := c.host.relaysOf(); r != nil {
		r.OwnerOutcome(ctx, sid, clientMsgID, delivered)
	}
}

func (c *Component) voidHumanSend(session, id string) {
	if session == "" || id == "" {
		return
	}
	if c.host.shareTurns != nil {
		c.host.shareTurns.Clear(session, id)
	}
	if c.host.humanSends != nil {
		c.host.humanSends.VoidSend(session, id)
	}
}

func (c *Component) logicalOwnerAction(w http.ResponseWriter, r *http.Request, sid, mid string, retry bool) bool {
	if c.host.logicalOwnerActFn != nil {
		return c.host.logicalOwnerActFn(w, r, sid, mid, retry)
	}
	if c.host.logicalOf == nil {
		return false
	}
	if lh := c.host.logicalOf(); lh != nil {
		return lh.LogicalOwnerAction(w, r, sid, mid, retry)
	}
	return false
}

func (c *Component) logicalInputConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, bool, error) {
	if c.host.logicalResolveFn != nil {
		conv, err := c.host.logicalResolveFn(ctx, machine, session)
		return conv, true, err
	}
	if c.host.logicalOf != nil {
		if lh := c.host.logicalOf(); lh != nil {
			conv, err := lh.LogicalInputConversation(ctx, machine, session)
			return conv, true, err
		}
	}
	return nil, false, nil
}

func (c *Component) logicalSwitchUnderWay(ctx context.Context, machine, id string) bool {
	if c.host.logicalSwitchFn != nil {
		return c.host.logicalSwitchFn(ctx, machine, id)
	}
	st, ok := c.host.Store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return false
	}
	var physical conversationhistory.Computers
	if c.host.logicalOf != nil {
		if lh := c.host.logicalOf(); lh != nil {
			physical = lh.PhysicalDevices()
		}
	}
	conv, err := conversationhistory.PhysicalConversation(ctx, st.LogicalConversation, conversationhistory.PhysicalAliases(physical, machine), id)
	return err == nil && conv != nil && !conv.Deleted && conv.Switch != nil && conv.Switch.Phase != "active"
}
