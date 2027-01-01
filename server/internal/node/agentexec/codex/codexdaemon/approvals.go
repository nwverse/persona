package codexdaemon

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
)

// noteChildApproval records that this exact command, when drawn in the live
// ancestor pane, has a native card. Even after settlement the TUI may replay
// it from its queue. Keep the evidence through that pane's terminal fallback,
// until the ancestor joins, the occupant changes, or the connection is gone.
func (c *Remote) noteChildApproval(thread, key string, command string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return
	}
	c.mu.Lock()
	var ancestors []Thread
	child := c.threads[thread]
	for parent := child.parent; parent != "" && parent != thread; {
		t := c.threads[parent]
		if t.id == "" || t.publicID == "" || t.parent == parent {
			break
		}
		ancestors = append(ancestors, t)
		if len(ancestors) == len(c.threads) {
			break // malformed ancestry
		}
		parent = t.parent
	}
	c.mu.Unlock()
	if len(ancestors) == 0 {
		return
	}
	n := c.pool
	v := n.panes.View()
	childAgent := v.Agent(child.publicID)
	var session, pane string
	var pid int
	for _, t := range ancestors {
		a := v.Agent(t.publicID)
		if codexask.LiveApprovalPane(a) {
			if !t.joined && (childAgent.PaneID == "" || childAgent.PaneID == a.PaneID) {
				session, pane, pid = t.publicID, a.PaneID, a.ForegroundPID
			}
			break
		}
	}
	if session != "" {
		n.approvals.Note(c.ctx, c, thread, key, session, pane, pid, command)
	}
}

type ApprovalScreens interface {
	Command(string) string
	PlanID(string, string) string
	Note(context.Context, *Remote, string, string, string, string, int, string)
	Settle(*Remote, string, string)
	Forget(*Remote, string)
}
