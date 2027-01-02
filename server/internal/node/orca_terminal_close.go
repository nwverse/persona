package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
)

// Attach the task receipt while the original creation is still current.
func (h *orcaHost) markOrcaTerminal(ctx context.Context, pane host.PaneRef, id string) {
	h.agentTabs.Mark(h.Host, &h.mu, pane, id, procStartMark, func(owner *recordwire.OrcaTerminal) {
		if ts := taskSpaceIn(ctx, h); ts != nil {
			owner.TaskID = ts.TaskID()
		}
		if task := startflow.TaskFrom(ctx); task != nil {
			owner.TaskToken = task.Token()
			task.Bound(pane.String())
		}
	})
}

// ClaimTerminalOwner promotes an unnamed Orca creation receipt when a delayed session ID binds to pane.
func (h *orcaHost) ClaimTerminalOwner(pane, id string) *recordwire.OrcaTerminal {
	return h.agentTabs.Claim(&h.mu, pane, id)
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

// PaneProcessesNow is a fresh process scan for this incarnation, independent of the display cache.
func (h *orcaHost) PaneProcessesNow(key string) ([]orca.Proc, error) {
	procs, err := h.scan()
	return procs[key], err
}

// InspectShell pairs the terminal's saved identity with the live process evidence.
func (h *orcaHost) InspectShell(ctx context.Context, owner recordwire.OrcaTerminal, agentPID int) (orca.Shell, bool) {
	return h.inspectCloseShell(ctx, reclaim.OrcaOwner(owner), agentPID)
}
