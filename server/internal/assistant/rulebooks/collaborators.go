package rulebooks

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type hostDeps struct {
	Host
	running          *atomic.Pointer[context.Context]
	storeInstalledFn func() bool
	guestBookOf      func() *meetingbook.Port
	directionsOf     func() *direction.Owner
	entriesOf        func() *entries.Component
	entriesEventsOf  func() EntriesEventPublisher
	ownerReaderHook  func(ctx context.Context, machine, session string) bool
	directionHook    func(ctx context.Context, id string) (string, bool)
}

// WithCollaborators wires independent collaborators directly onto Component; any nil collaborator fails closed.
func WithCollaborators(
	running *atomic.Pointer[context.Context],
	storeInstalled func() bool,
	guestBook func() *meetingbook.Port,
	directions func() *direction.Owner,
	entriesComp func() *entries.Component,
	entriesEvents func() EntriesEventPublisher,
) Option {
	return func(c *Component) {
		c.host.running = running
		c.host.storeInstalledFn = storeInstalled
		c.host.guestBookOf = guestBook
		c.host.directionsOf = directions
		c.host.entriesOf = entriesComp
		c.host.entriesEventsOf = entriesEvents
	}
}

func (c *Component) isRunning() bool {
	return c.host.running != nil && c.host.running.Load() != nil
}

func (c *Component) storeInstalled() bool {
	return c.host.storeInstalledFn != nil && c.host.storeInstalledFn()
}

func (c *Component) ownerReader(ctx context.Context, machine, session string) bool {
	if c.host.ownerReaderHook != nil {
		return c.host.ownerReaderHook(ctx, machine, session)
	}
	if c.host.guestBookOf != nil {
		if p := c.host.guestBookOf(); p != nil {
			_, guest, err := p.GuestOf(ctx, machine, session)
			return err == nil && !guest && !requestrole.Outward(ctx)
		}
	}
	return false
}

func (c *Component) directionProject(ctx context.Context, id string) (string, bool) {
	if c.host.directionHook != nil {
		return c.host.directionHook(ctx, id)
	}
	if c.host.directionsOf != nil {
		if o := c.host.directionsOf(); o != nil {
			if d, ok, _ := o.Snapshot(ctx, id); ok {
				return d.Project, d.EndedAt == nil
			}
		}
	}
	return "", false
}

func (c *Component) entriesReadAccess(id string) (bool, bool) {
	if c.host.entriesOf != nil {
		if e := c.host.entriesOf(); e != nil {
			return e.ReadAccess(id)
		}
	}
	return false, false
}

func (c *Component) emitEntriesChanged(ev assistantwire.AssistantEntriesChanged) error {
	if c.host.entriesEventsOf != nil {
		if pub := c.host.entriesEventsOf(); pub != nil {
			return pub.EntriesEvent(assistantwire.EventAssistantEntriesChanged, ev)
		}
	}
	return nil
}
