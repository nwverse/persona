package autocompact

import (
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/proto"
)

type collaborators struct {
	relaysOf            func() *relay.Ledger
	meetingHooksOf      func() *meetingbook.Hooks
	pendingQuestionsOf  func() []proto.Interaction
	devicesOf           func() ports.Devices
	pendingInteractOf   func() []proto.Interaction
	scheduleSuperviseFn func()

	// Package-internal test hooks; nil in production.
	nonPreemptHook func(id string) bool
	queuedHook     func(id string) int
	meetingHook    func(machine, session string) bool
}

// WithCollaborators wires independent construction-time collaborators onto Component without routing them through Host.
// Nil or nil-returning collaborators fail closed: missing relay, meeting-hook, or pending-interaction readers treat the
// conversation as busy rather than admitting automatic compaction, and a missing devices reader treats the fleet as
// absent.
func WithCollaborators(
	relaysOf func() *relay.Ledger,
	meetingHooksOf func() *meetingbook.Hooks,
	pendingQuestionsOf func() []proto.Interaction,
	devicesOf func() ports.Devices,
	pendingInteractionsOf func() []proto.Interaction,
	scheduleSupervision func(),
) Option {
	return func(c *Component) {
		c.relaysOf = relaysOf
		c.meetingHooksOf = meetingHooksOf
		c.pendingQuestionsOf = pendingQuestionsOf
		c.devicesOf = devicesOf
		c.pendingInteractOf = pendingInteractionsOf
		c.scheduleSuperviseFn = scheduleSupervision
	}
}

func (c *Component) hasNonPreemptibleQueuedRelay(id string) bool {
	if c == nil {
		return true
	}
	if c.nonPreemptHook != nil {
		return c.nonPreemptHook(id)
	}
	if c.relaysOf == nil {
		return true
	}
	r := c.relaysOf()
	return r == nil || r.BlocksPreemption(id)
}

func (c *Component) queuedFor(id string) int {
	if c == nil {
		return 1
	}
	if c.queuedHook != nil {
		return c.queuedHook(id)
	}
	if c.relaysOf == nil {
		return 1
	}
	r := c.relaysOf()
	if r == nil {
		return 1
	}
	return r.QueueCount(id)
}

func (c *Component) meetingTurnNow(machine, session string) bool {
	if c == nil {
		return true
	}
	if c.meetingHook != nil {
		return c.meetingHook(machine, session)
	}
	if c.meetingHooksOf == nil {
		return true
	}
	mh := c.meetingHooksOf()
	return mh == nil || mh.TurnNow(machine, session)
}

func (c *Component) fleetOn() bool {
	if c == nil || c.devicesOf == nil {
		return false
	}
	return c.devicesOf() != nil
}

func (c *Component) schedulePendingSupervision() {
	if c != nil && c.scheduleSuperviseFn != nil {
		c.scheduleSuperviseFn()
	}
}
