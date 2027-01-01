package rulebooks

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// rewriteLeaderRoles maps stored leader:<id> roles to stable ids. Project/name roles do not resolve to a direction and
// are preserved. A mapping error aborts the save.
func (c *Component) rewriteLeaderRoles(ctx context.Context, roles []string) ([]string, error) {
	out := make([]string, len(roles))
	for i, role := range roles {
		if id, ok := strings.CutPrefix(role, "leader:"); ok && id != "" {
			key, err := c.host.DirectionKey(ctx, id)
			if err != nil {
				return nil, err
			}
			if key != "" {
				out[i] = "leader:" + key
				continue
			}
		}
		out[i] = role
	}
	return out, nil
}

// displayLeaderRoles renders fixed ids as current lead conversations; unresolved roles are kept.
func (c *Component) displayLeaderRoles(ctx context.Context, roles []string) []string {
	out := make([]string, len(roles))
	for i, role := range roles {
		if id, ok := strings.CutPrefix(role, "leader:"); ok && id != "" {
			if lead, ok := c.host.DirectionLead(ctx, id); ok && lead != "" {
				out[i] = "leader:" + lead
				continue
			}
		}
		out[i] = role
	}
	return out
}

func (c *Component) rewriteBookKeys(ctx context.Context, books []assistantwire.RulebookConfig) ([]assistantwire.RulebookConfig, error) {
	for i := range books {
		var err error
		if books[i].Audience.Roles, err = c.rewriteLeaderRoles(ctx, books[i].Audience.Roles); err != nil {
			return nil, err
		}
		if books[i].Writers.Roles, err = c.rewriteLeaderRoles(ctx, books[i].Writers.Roles); err != nil {
			return nil, err
		}
	}
	return books, nil
}

func (c *Component) displayBookKeys(ctx context.Context, books []assistantwire.RulebookConfig) []assistantwire.RulebookConfig {
	for i := range books {
		books[i].Audience.Roles = c.displayLeaderRoles(ctx, books[i].Audience.Roles)
		books[i].Writers.Roles = c.displayLeaderRoles(ctx, books[i].Writers.Roles)
	}
	return books
}
