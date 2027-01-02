package fleetlive

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// DisplayPrefs is the read-only Agents display-settings collaborator (*agentprefs.Component) providing the
// quiet-mode unread preference without introducing a package cycle through traytell.
type DisplayPrefs interface {
	HideAgentIntroducedUnread(ctx context.Context) bool
}

type collaborators struct {
	devices          func() ports.Devices
	hub              func() ports.Hub
	displayPrefs     func() DisplayPrefs
	forgetCountsTold func()
	todoCounts       func() opt.Option[assistantwire.TodoCounts]
	turns            *donealert.Book
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators onto Component without routing them through Host:
//   - devices: manager connections to computers (nil or nil-returning means the fleet is off, produces empty usage
//     stats, and skips Persona Link attention delivery).
//   - hub: connection to the hub (nil or nil-returning skips EventFleetLive delivery).
//   - displayPrefs: display-settings collaborator (*agentprefs.Component) for HideAgentIntroducedUnread (nil or
//     nil-returning defaults to false).
//   - forgetCountsTold: invalidates the cached counts-view delivery flag on forced LiveChanged(true) (nil is a no-op).
//   - todoCounts: latest computed to-do counts for the counts view (nil returns opt.None).
//   - turns: finished-turn book providing StartOf for working agents (nil returns zero time).
func WithCollaborators(
	devices func() ports.Devices,
	hub func() ports.Hub,
	displayPrefs func() DisplayPrefs,
	forgetCountsTold func(),
	todoCounts func() opt.Option[assistantwire.TodoCounts],
	turns *donealert.Book,
) Option {
	return func(c *Component) {
		c.deps = collaborators{
			devices:          devices,
			hub:              hub,
			displayPrefs:     displayPrefs,
			forgetCountsTold: forgetCountsTold,
			todoCounts:       todoCounts,
			turns:            turns,
		}
	}
}

func (c *Component) devices() ports.Devices {
	if c.deps.devices == nil {
		return nil
	}
	return c.deps.devices()
}

func (c *Component) hub() ports.Hub {
	if c.deps.hub == nil {
		return nil
	}
	return c.deps.hub()
}

func (c *Component) fleetOn() bool { return c.devices() != nil }

func (c *Component) machineName(devs ports.Devices, id string) string {
	if devs != nil && id != "" {
		if sum, ok := devs.Summary(id); ok && sum.Name != "" {
			return sum.Name
		}
	}
	return id
}

func (c *Component) hideAgentIntroducedUnread(ctx context.Context) bool {
	if c.deps.displayPrefs == nil {
		return false
	}
	prefs := c.deps.displayPrefs()
	if prefs == nil {
		return false
	}
	return prefs.HideAgentIntroducedUnread(ctx)
}

func (c *Component) forgetCountsTold() {
	if c.deps.forgetCountsTold != nil {
		c.deps.forgetCountsTold()
	}
}

func (c *Component) todoCounts() opt.Option[assistantwire.TodoCounts] {
	if c.deps.todoCounts == nil {
		return opt.None[assistantwire.TodoCounts]()
	}
	return c.deps.todoCounts()
}

func (c *Component) turnStart(key string) time.Time {
	if c.deps.turns == nil {
		return time.Time{}
	}
	return c.deps.turns.StartOf(key)
}
