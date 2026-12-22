package knowledge

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

type searchRecallHost interface {
	RecallKnowledgeSearch(context.Context, string, int, bool, func(string) bool) []assistantwire.KBSemanticMatch
}

// SearchRecall adds primary-engine matches to an owner search. With filters,
// only candidates with a compatible archive reference can be included.
func (c *Component) SearchRecall(ctx context.Context, e *kb.Engine, query, kind string, messages bool, limit int) []assistantwire.KBSemanticMatch {
	return c.recallSearch(ctx, query, limit, false, func(ref string) bool {
		if !kb.SearchPathMatches(ref, kind, messages) {
			return kind == "" && messages
		}
		return searchSourceNotSensitive(e, ref)
	})
}

func searchSourceNotSensitive(e *kb.Engine, ref string) bool {
	sensitive, category, _ := e.EntitySensitivityFromRel(ref)
	return !kb.DocSensitive(sensitive, category)
}

func (c *Component) recallSearch(ctx context.Context, query string, limit int, worker bool, allow func(string) bool) []assistantwire.KBSemanticMatch {
	query = strings.TrimSpace(query)
	if h, ok := c.host.(searchRecallHost); ok && query != "" && len(query) <= 4096 {
		return h.RecallKnowledgeSearch(ctx, query, limit, worker, allow)
	}
	return nil
}
