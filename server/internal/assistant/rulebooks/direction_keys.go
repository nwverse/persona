package rulebooks

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A rulebook's leader:<x> role is kept by the id of the direction (#52733) and written and shown by the conversation
// that leads it; an x that is no direction, a project, is kept as it is. Only roles that name an x need the directions.
const leaderRolePrefix = "leader:"

func (c *Component) identities(ctx context.Context, books ...assistantwire.RulebookConfig) (supervisionstore.Identities, error) {
	for _, b := range books {
		for _, roles := range [][]string{b.Audience.Roles, b.Writers.Roles} {
			for _, role := range roles {
				if strings.HasPrefix(role, leaderRolePrefix) {
					return supervisionstore.ReadIdentities(ctx, c.host.Store())
				}
			}
		}
	}
	return supervisionstore.Identities{}, nil
}

// withRoles are books with the x of each role as as gives it. A role as refuses is left out: the roles left, or none,
// are then all that reads or writes the rulebook.
func withRoles(books []assistantwire.RulebookConfig, as func(string) (string, bool)) []assistantwire.RulebookConfig {
	convert := func(roles []string) []string {
		if roles == nil {
			return nil
		}
		out := make([]string, 0, len(roles))
		for _, role := range roles {
			if x, named := strings.CutPrefix(role, leaderRolePrefix); named {
				x, ok := as(x)
				if !ok {
					continue
				}
				role = leaderRolePrefix + x
			}
			out = append(out, role)
		}
		return out
	}
	out := make([]assistantwire.RulebookConfig, len(books))
	for i, b := range books {
		b.Audience.Roles, b.Writers.Roles = convert(b.Audience.Roles), convert(b.Writers.Roles)
		out[i] = b
	}
	return out
}

// shownRulebooks are the rulebooks the owner set up as anyone outside reads them.
func (c *Component) shownRulebooks(ctx context.Context) ([]assistantwire.RulebookConfig, error) {
	books := c.LoadRulebooks(ctx)
	ids, err := c.identities(ctx, books...)
	if err != nil {
		return nil, err
	}
	return withRoles(books, ids.Shown), nil
}

// ledBy is the key of the direction conversation leads, for the roles of books. Unread it is empty, which no role
// names: the leader role still counts.
func (c *Component) ledBy(ctx context.Context, conversation string, books ...assistantwire.RulebookConfig) string {
	ids, err := c.identities(ctx, books...)
	if err != nil {
		c.host.Logf("rulebooks: the direction of %s: %v", conversation, err)
		return ""
	}
	return ids.Led(conversation)
}
