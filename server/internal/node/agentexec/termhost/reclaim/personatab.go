package reclaim

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
)

type agentWorktreeKey struct{}

// WithAgentWorktree says whether the worktree.create this ctx carries is the assistant's, for an Agent (for_agent).
func WithAgentWorktree(ctx context.Context, forAgent bool) context.Context {
	if !forAgent {
		return ctx
	}
	return context.WithValue(ctx, agentWorktreeKey{}, true)
}

// MarkWorktreeShell marks the first shell of a worktree the assistant made for an Agent (WithAgentWorktree) as
// Persona's: herdr's persona_worktree token, or, on an engine without tokens, the node's in-memory record. A worktree
// the user makes, or one with no first pane, is left unmarked.
func (n local) MarkWorktreeShell(ctx context.Context, h host.Host, created *host.Created) {
	if on, _ := ctx.Value(agentWorktreeKey{}).(bool); !on || created == nil || created.Pane.ID == "" {
		return
	}
	if r, ok := h.(host.MetadataReporter); ok {
		mark := "1"
		if err := r.ReportMetadata(ctx, created.Pane, "persona", map[string]*string{WorktreeToken: &mark}); err != nil {
			if hh, ok := h.(markReporter); ok {
				n.noteHerdrWorktreeMark(ctx, hh, created.Pane)
			}
			return
		}
		n.clearHerdrWorktreeMark(created.Pane.String())
		return
	}
	n.mu.Lock()
	n.book.MarkWorktree(created.Pane.String())
	n.mu.Unlock()
}

func (n local) noteHerdrWorktreeMark(ctx context.Context, hh markReporter, pane host.PaneRef) {
	if hh == nil || pane.ID == "" {
		return
	}
	server := hh.ServerID(ctx, pane)
	if server == "" {
		return
	}
	n.mu.Lock()
	n.book.RememberWorktree(pane.String(), server)
	n.mu.Unlock()
}

func (n local) clearHerdrWorktreeMark(pane string) {
	n.mu.Lock()
	delete(n.book.herdrWorktreeMarks, pane)
	n.mu.Unlock()
}
