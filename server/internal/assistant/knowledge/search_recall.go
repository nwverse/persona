package knowledge

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

type searchRecallHost interface {
	SearchRecall(context.Context, *kb.Engine, string, string, bool, int) []assistantwire.KBSemanticMatch
}

// SearchRecall delegates the optional primary-engine search without making the
// knowledge component depend on the assistant root's concrete type.
func (c *Component) SearchRecall(ctx context.Context, e *kb.Engine, query, kind string, messages bool, limit int) []assistantwire.KBSemanticMatch {
	h, ok := c.host.(searchRecallHost)
	if !ok {
		return nil
	}
	return h.SearchRecall(ctx, e, query, kind, messages, limit)
}
