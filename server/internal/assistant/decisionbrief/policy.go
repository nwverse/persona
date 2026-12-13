package decisionbrief

import (
	"context"

	"github.com/nwverse/persona/server/internal/toolschema"
)

// Policy scopes the two new context fields to their owning MCP operation.
// Its zero value preserves strict validation for non-MCP callers and rework.
type Policy struct {
	ctx           context.Context
	tool          string
	contextFields toolschema.CompatPolicy
}

func ForAsk(ctx context.Context) Policy { return Policy{ctx, "ask_user", toolschema.GracefulDegrade} }
func ForEscalation(ctx context.Context) Policy {
	return Policy{ctx, "ask_escalate", toolschema.GracefulDegrade}
}
func ForReview(ctx context.Context, needsUser bool) Policy {
	if !needsUser {
		return Policy{}
	}
	return Policy{ctx, "task_review", toolschema.GracefulDegrade}
}

func (p Policy) Required(err error) error {
	if p.ctx == nil {
		return err
	}
	return toolschema.RequireCurrent.Resolve(p.ctx, p.tool, err)
}

// Missing always returns a non-nil slice to distinguish a checked review
// from callers that do not request decision-brief validation.
func (p Policy) Missing(prior, changed, recommend string) []string {
	return p.missing(prior, changed, []string{recommend}, false, true)
}
