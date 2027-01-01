package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
)

type agentWorktreeKey struct{}

// withAgentWorktree says whether the worktree.create this ctx carries is the assistant's, for an Agent (for_agent).
func withAgentWorktree(ctx context.Context, forAgent bool) context.Context {
	if !forAgent {
		return ctx
	}
	return context.WithValue(ctx, agentWorktreeKey{}, true)
}

// markWorktreeShell marks the first shell of a worktree the assistant made for an Agent (withAgentWorktree) as
// Persona's: herdr's persona_worktree token, or, on an engine without tokens, the node's in-memory record. A worktree
// the user makes, or one with no first pane, is left unmarked.
func (n *Node) markWorktreeShell(ctx context.Context, h host.Host, created *host.Created) {
	if on, _ := ctx.Value(agentWorktreeKey{}).(bool); !on || created == nil || created.Pane.ID == "" {
		return
	}
	if r, ok := h.(host.MetadataReporter); ok {
		mark := "1"
		_ = r.ReportMetadata(ctx, created.Pane, "persona", map[string]*string{reclaim.WorktreeToken: &mark})
		return
	}
	n.mu.Lock()
	n.terminals.MarkWorktree(created.Pane.String())
	n.mu.Unlock()
}
