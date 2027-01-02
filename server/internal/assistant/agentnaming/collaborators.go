package agentnaming

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/proto"
)

// ArchiveLookup reads one machine's archived session row from the archive collaborator (*agentarchive.Owner),
// using a narrow interface to avoid the agent/archive -> agentnaming transitive import cycle.
type ArchiveLookup interface {
	Lookup(ctx context.Context, machine, sid string) (proto.Session, bool, error)
}

// DisplayPrefs reads the herdr tab-name preference from the display-settings collaborator (*agentprefs.Component).
type DisplayPrefs interface {
	UseHerdrTabName(ctx context.Context) bool
}

type collaborators struct {
	devices          func() ports.Devices
	models           func() *models.Component
	archives         func() ArchiveLookup
	displayPrefs     func() DisplayPrefs
	interactionPages func() InteractionPager
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators directly onto Component without routing them through Host.
// Every collaborator fails closed without panicking when omitted or returning nil:
//   - devices: manager connections to computers (nil or nil-returning means the fleet is off).
//   - models: naming model component (nil or nil-returning skips/refuses naming as model_not_configured).
//   - archives: archived-session lookup collaborator (*agentarchive.Owner; nil or nil-returning reports no archived row).
//   - displayPrefs: Agents display-settings collaborator (*agentprefs.Component; nil or nil-returning defaults to false).
//   - interactionPages: interaction history pager (nil or nil-returning reports no pager available).
func WithCollaborators(
	devices func() ports.Devices,
	modelsOf func() *models.Component,
	archives func() ArchiveLookup,
	displayPrefs func() DisplayPrefs,
	interactionPages func() InteractionPager,
) Option {
	return func(c *Component) {
		c.deps = collaborators{
			devices:          devices,
			models:           modelsOf,
			archives:         archives,
			displayPrefs:     displayPrefs,
			interactionPages: interactionPages,
		}
	}
}

func (c *Component) fleetOn() bool {
	if c.deps.devices == nil {
		return false
	}
	return c.deps.devices() != nil
}

func (c *Component) models() *models.Component {
	if c.deps.models == nil {
		return nil
	}
	return c.deps.models()
}

func (c *Component) archivedRow(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
	if c.deps.archives == nil {
		return proto.Session{}, false, nil
	}
	a := c.deps.archives()
	if a == nil {
		return proto.Session{}, false, nil
	}
	return a.Lookup(ctx, machine, sid)
}

func (c *Component) useHerdrTabName(ctx context.Context) bool {
	if c.deps.displayPrefs == nil {
		return false
	}
	p := c.deps.displayPrefs()
	if p == nil {
		return false
	}
	return p.UseHerdrTabName(ctx)
}

func (c *Component) interactionPages() InteractionPager {
	if c.deps.interactionPages == nil {
		return nil
	}
	return c.deps.interactionPages()
}
