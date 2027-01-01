package reclaim

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
)

// RefreshBeforeClose drops a cached Orca agent that may already have returned to the shell.
// The caller reloads both the current agent and the session record after a refresh.
func (n Flow) RefreshBeforeClose(ctx context.Context, pane string) (bool, error) {
	if host.ParsePane(pane).Kind != host.Orca {
		return false, nil
	}
	h := n.hosts.Get(host.Orca)
	if h == nil {
		return false, nil
	}
	return true, n.inventory.RefreshHostInventory(ctx, false, h)
}

// saveBeforeClose captures the last screen on hosts with a restorable terminal tail.
func (n Flow) saveBeforeClose(ctx context.Context, ref host.PaneRef, id string) error {
	if ref.Kind != host.Herdr {
		return nil
	}
	return SaveTerminalTail(ctx, n.hosts.Get(host.Herdr), ref, id, n.dir, localpath.WriteAtomic)
}

func (Flow) ChangedPane() error { return orca.TerminalChangedRefusal() }

// CloseLive checks the capability before any interrupt. Capture a restorable
// tail and pass the same guard to the driver for each key and the final close.
func (n Flow) CloseLive(ctx context.Context, id string, h host.Host, ref host.PaneRef, a host.Agent, before func() error) error {
	org, ok := h.(host.Organizer)
	if !ok {
		return termhost.Unsupported(h)
	}
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	if err := n.saveBeforeClose(ctx, ref, id); err != nil {
		return err
	}
	_, err := termhost.NewPaneCloseDriver(h, org, ref, a.WorkspaceID, a.TabID, before).Close(ctx, agentexec.SessionBinding(id), agentexec.CloseRequest{})
	return err
}
