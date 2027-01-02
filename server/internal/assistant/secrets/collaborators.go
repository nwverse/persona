package secrets

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var errGuestBookUnavailable = errors.New("guest book unavailable")

type hostDeps struct {
	Host
	devicesOf        func() ports.Devices
	refsOf           func() models.LauncherSecrets
	guestsOf         func() *meetingbook.Port
	ownerCardMaxWait func() time.Duration
	handoffCardWait  func() time.Duration
	runCardWait      func() time.Duration
}

// WithCollaborators wires independent Core collaborators and dynamic card-wait readers directly onto Component without
// routing them through Host. Any omitted, nil-returning, or non-positive collaborator fails closed:
//   - nil devices reports no known machines and falls back to the raw machine id as its display label;
//   - nil refs reports no secretStorage provider so secret_store refuses as unavailable;
//   - nil guestBook returns a non-nil error so secret_store refuses with ToolErrorUnavailable rather than bypassing guest isolation;
//   - nil or non-positive card waits resolve to 0 (immediately expired / zero seen TTL, never extending approval lifetime).
func WithCollaborators(
	devices func() ports.Devices,
	refs func() models.LauncherSecrets,
	guests func() *meetingbook.Port,
	ownerCardMaxWait func() time.Duration,
	handoffCardWait func() time.Duration,
	runCardWait func() time.Duration,
) Option {
	return func(c *Component) {
		c.host.devicesOf = devices
		c.host.refsOf = refs
		c.host.guestsOf = guests
		c.host.ownerCardMaxWait = ownerCardMaxWait
		c.host.handoffCardWait = handoffCardWait
		c.host.runCardWait = runCardWait
	}
}

func (c *Component) ownerCardMaxWait() time.Duration {
	if c.host.ownerCardMaxWait == nil {
		return 0
	}
	if d := c.host.ownerCardMaxWait(); d > 0 {
		return d
	}
	return 0
}

func (c *Component) handoffCardWait() time.Duration {
	if c.host.handoffCardWait == nil {
		return 0
	}
	if d := c.host.handoffCardWait(); d > 0 {
		return d
	}
	return 0
}

func (c *Component) runCardWait() time.Duration {
	if c.host.runCardWait == nil {
		return 0
	}
	if d := c.host.runCardWait(); d > 0 {
		return d
	}
	return 0
}

func (c *Component) devices() ports.Devices {
	if c.host.devicesOf == nil {
		return nil
	}
	return c.host.devicesOf()
}

func (c *Component) knowsMachine(machine string) bool {
	if machine == "" {
		return false
	}
	d := c.devices()
	return d != nil && d.Has(machine)
}

func (c *Component) machineByName(ctx context.Context, id string) (assistantwire.Device, bool) {
	return assistantwire.FindMachine(c.host.DeviceList(ctx), id)
}

func (c *Component) machineIDs(ctx context.Context) string {
	return assistantwire.MachineIDs(c.host.DeviceList(ctx))
}

func (c *Component) machineName(id string) string {
	if id == "" {
		return ""
	}
	if d := c.devices(); d != nil {
		if s, ok := d.Summary(id); ok && s.Name != "" {
			return s.Name
		}
	}
	return id
}

func (c *Component) refs() models.LauncherSecrets {
	if c.host.refsOf == nil {
		return nil
	}
	return c.host.refsOf()
}

func (c *Component) isGuestSession(ctx context.Context, machine, session string) (bool, error) {
	if c.host.guestsOf == nil {
		return false, errGuestBookUnavailable
	}
	g := c.host.guestsOf()
	if g == nil {
		return false, errGuestBookUnavailable
	}
	_, guest, err := g.GuestOf(ctx, machine, session)
	return guest, err
}
