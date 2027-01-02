package rulebooks

import (
	"context"
	"strings"
)

// CallerRoles accepts only the exact session checked by the assistant. Unlike a
// writer lookup, this authorization cannot strip a machine prefix or whitespace.
func (c *Component) CallerRoles(ctx context.Context, session string) []string {
	if c == nil || c.host.Host == nil || session == "" || strings.TrimSpace(session) != session || strings.Contains(session, "/") {
		return nil
	}
	if session == c.host.Settings(ctx).main {
		return []string{"main"}
	}
	if !c.host.IsLeader(ctx, session) {
		return nil
	}
	// A stale appointment must not keep even the generic leader grant.
	project, open := c.directionProject(ctx, session)
	if !open {
		return nil
	}
	roles := []string{"leader", "leader:" + session}
	if project != "" && project != session {
		roles = append(roles, "leader:"+project)
	}
	return roles
}
