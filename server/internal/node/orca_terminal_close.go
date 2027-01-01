package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
)

type orcaStartTerminal struct {
	id string // empty until a runtime that assigns its own session id is bound
	recordwire.OrcaTerminal
}

// markOrcaTerminal runs only after newTab created a terminal. An adopted pane
// and a retry in a kept pane never mint a new ownership record or task receipt.
func (h *orcaHost) markOrcaTerminal(ctx context.Context, pane host.PaneRef, id string) {
	t, _ := h.Created(pane.ID)
	if t.Handle == "" || t.IncarnationID == "" || t.WorktreeID == "" || !t.AcceptedCreateEnv || t.ProcessID <= 0 {
		return
	}
	start := procStartMark(t.ProcessID)
	if start == "" {
		return
	}
	h.BindCreation(pane.ID, t, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		owner := recordwire.OrcaTerminal{Pane: pane.String(), Workspace: t.WorktreeID, Handle: t.Handle,
			Incarnation: t.IncarnationID, RootPID: t.ProcessID, RootStart: start}
		if ts := taskSpaceIn(ctx, h); ts != nil {
			owner.TaskID = ts.taskID()
		}
		if task, _ := ctx.Value(taskTerminalStartKey{}).(*taskTerminalStart); task != nil {
			owner.TaskToken = task.token
			task.pane = pane.String()
		}
		if h.agentTabs == nil {
			h.agentTabs = map[string]orcaStartTerminal{}
		}
		h.agentTabs[pane.ID] = orcaStartTerminal{id: id, OrcaTerminal: owner}
	})
}

func (h *orcaHost) ClaimTerminalOwner(pane, id string) *recordwire.OrcaTerminal {
	if !validID(id) {
		return nil
	}
	ref := host.ParsePane(pane)
	if ref.Kind != host.Orca {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	start, ok := h.agentTabs[ref.ID]
	if !ok || start.id != "" && start.id != id {
		return nil
	}
	start.id = id
	h.agentTabs[ref.ID] = start
	return &start.OrcaTerminal
}

// closeRejectedBackendTab can release a launch receipt only after the new
// terminal is confirmed closed. Orca's ordinary close ignores the kill receipt.
func (n *Node) closeRejectedBackendTab(ctx context.Context, launch host.Launcher, created *host.Created, ws string) bool {
	h, ok := launch.(*orcaHost)
	if !ok {
		return termflow.CloseNewTab(ctx, adoptedPane(ctx) != nil, launch, created, ws)
	}
	if adoptedPane(ctx) != nil {
		return false
	}
	made, _ := h.Created(created.Pane.ID)
	pane := created.Pane.String()
	owner := recordwire.OrcaTerminal{Pane: pane, Workspace: made.WorktreeID, Handle: made.Handle, Incarnation: made.IncarnationID}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	t, err := h.CloseTarget(ctx, pane, orcahost.CloseTerminal{Handle: owner.Handle, IncarnationID: owner.Incarnation, WorktreeID: owner.Workspace}, false, orca.TerminalChangedRefusal)
	return err == nil && t.Handle != "" && n.hosts.Get(host.Orca) == h && h.CloseVerified(ctx, t) == nil
}

// CloseRuntime exposes the same host that owns the verified close and incarnation reads.
func (h *orcaHost) CloseRuntime() *orcahost.Host { return h.Host }

func orcaCloseInspector() orca.CloseInspector {
	return orca.NewCloseInspector(hostproc.Lister(func(ctx context.Context) (map[int]hostproc.Proc, error) {
		procs, err := listProcs(ctx)
		if err != nil {
			return nil, err
		}
		return hostProcs(procs), nil
	}), procStartMark)

}

// hostProcs projects the node process table onto the execution-domain hostproc value.
func hostProcs(procs map[int]proc) map[int]hostproc.Proc {
	out := make(map[int]hostproc.Proc, len(procs))
	for pid, p := range procs {
		out[pid] = hostproc.NewProc(p.ppid, p.tty, p.cmd)
	}
	return out
}

// closeOrcaTaskSpace retires the task's stopped terminals individually. The
// worktree itself can belong to the user or contain several tasks' terminals.
func (n *Node) closeOrcaTaskSpace(ctx context.Context, task, workspace string) (orca.TaskSpaceCloseResult, error) {
	if task == "" || workspace == "" {
		return orca.TaskSpaceCloseResult{}, errors.New("task_id and workspace_id are required")
	}
	h, ok := n.hosts.Get(host.Orca).(*orcaHost)
	if !ok {
		return orca.TaskSpaceCloseResult{}, errors.New("Orca is unavailable")
	}
	members, targets := n.state.HostedTaskSpace(host.Orca, task, workspace)
	if len(members) == 0 {
		return orca.TaskSpaceCloseResult{}, sessionexec.Refusal(notTaskSpace, "the node has no record of this task in the Orca workspace", nil)
	}
	// The manager's list and the last display scan can lag a resume.
	if _, err := h.Processes(0); err != nil {
		return orca.TaskSpaceCloseResult{}, err
	}
	if err := n.refreshHosts(ctx, h); err != nil {
		return orca.TaskSpaceCloseResult{}, err
	}
	for _, a := range n.panes.View().Agents() {
		if a.PaneID != "" && members[a.PaneID] {
			return orca.TaskSpaceCloseResult{}, sessionexec.Refusal(taskSpaceBusyCode, "an Agent in this Orca task is still running", nil)
		}
	}
	var closed bool
	var pending error
	for id, st := range targets {
		ok, err := n.reclaimer().CloseStoppedOrcaTaskTab(ctx, h, id, st)
		closed = closed || ok
		pending = errors.Join(pending, err)
	}
	if closed {
		n.notifySessions()
	}
	return orca.TaskSpaceCloseResult{Closed: closed}, pending
}

// PaneProcessesNow is a fresh process scan for this incarnation, independent of the display cache.
func (h *orcaHost) PaneProcessesNow(key string) ([]orca.Proc, error) {
	procs, err := h.scan()
	return procs[key], err
}

// InspectShell pairs the terminal's saved identity with the live process evidence.
func (h *orcaHost) InspectShell(ctx context.Context, owner recordwire.OrcaTerminal, agentPID int) (orca.Shell, bool) {
	return h.inspectCloseShell(ctx, reclaim.OrcaOwner(owner), agentPID)
}
