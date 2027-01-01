package reclaim

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// CloseOrcaTaskSpace retires the task's stopped terminals individually. The
// worktree itself can belong to the user or contain several tasks' terminals.
func (n Flow) CloseOrcaTaskSpace(ctx context.Context, task, workspace string) (orca.TaskSpaceCloseResult, error) {
	if task == "" || workspace == "" {
		return orca.TaskSpaceCloseResult{}, errors.New("task_id and workspace_id are required")
	}
	h, ok := n.hosts.Get(host.Orca).(orcaTerminal)
	processes, canRead := h.(interface {
		Processes(time.Duration) (map[string][]orcahost.Process, error)
	})
	if !ok || !canRead {
		return orca.TaskSpaceCloseResult{}, errors.New("Orca is unavailable")
	}
	members, targets := n.state.HostedTaskSpace(host.Orca, task, workspace)
	if len(members) == 0 {
		return orca.TaskSpaceCloseResult{}, sessionexec.Refusal("not_task_workspace", "the node has no record of this task in the Orca workspace", nil)
	}
	// The manager's list and the last display scan can lag a resume.
	if _, err := processes.Processes(0); err != nil {
		return orca.TaskSpaceCloseResult{}, err
	}
	if err := n.inventory.RefreshHostInventory(ctx, false, h); err != nil {
		return orca.TaskSpaceCloseResult{}, err
	}
	for _, a := range n.panes.View().Agents() {
		if a.PaneID != "" && members[a.PaneID] {
			return orca.TaskSpaceCloseResult{}, sessionexec.Refusal("task_workspace_busy", "an Agent in this Orca task is still running", nil)
		}
	}
	var closed bool
	var pending error
	for id, st := range targets {
		ok, err := n.CloseStoppedOrcaTaskTab(ctx, h, id, st)
		closed = closed || ok
		pending = errors.Join(pending, err)
	}
	if closed {
		n.announce.NotifySessions()
	}
	return orca.TaskSpaceCloseResult{Closed: closed}, pending
}
