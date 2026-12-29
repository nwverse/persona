package rulebooks

import (
	"context"
	"slices"
	"strings"
)

// CallerRoles resolves the authoritative role grants for an already authenticated assistant conversation: main for
// the main conversation, and for a leader the generic leader role plus leader:<conversation id> and
// leader:<direction project>. It mirrors rulebookWriterRole's matching semantics. The caller must already have
// excluded background, scheduled, channel/topic, space, guest, agent and unresolved callers; an empty or unknown
// identity yields no grants.
func (c *Component) CallerRoles(ctx context.Context, session string) []string {
	if c == nil || c.host == nil {
		return nil
	}
	canonical := canonicalCallerSession(session)
	if canonical == "" {
		return nil
	}
	leader := c.host.IsLeader(ctx, canonical)
	project := ""
	if leader {
		project, _ = c.host.DirectionProject(ctx, canonical)
	}
	return callerRoleGrants(canonical, c.host.MainConversation(ctx), leader, project)
}

func canonicalCallerSession(session string) string {
	session = strings.TrimSpace(session)
	if i := strings.LastIndex(session, "/"); i >= 0 {
		session = session[i+1:]
	}
	return session
}

// callerRoleGrants is the pure role resolution shared by the gate-facing method and its synthetic tests.
func callerRoleGrants(session, main string, leader bool, project string) []string {
	session = canonicalCallerSession(session)
	if session == "" {
		return nil
	}
	var roles []string
	if main != "" && session == main {
		roles = append(roles, "main")
	}
	if !leader {
		return roles
	}
	for _, role := range []string{"leader", "leader:" + session, "leader:" + project} {
		if role == "leader:" || slices.Contains(roles, role) {
			continue
		}
		roles = append(roles, role)
	}
	return roles
}
