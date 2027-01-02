package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) terminalModesRow(s *proto.Session, m metadata.Meta) {
	confirmed, at := n.books().Picks().ProjectEffort(s)
	s.PermissionMode, s.Effort = n.currentModesWithEffort(s.SessionID, m, confirmed, at)
}
func (p terminalModelOps) ModelArg(launcher, model string) string {
	return p.n.launcherConfig().ClaudeModelArg(launcher, model)
}
func (p terminalModelOps) ManagedLauncher(launcher string) (proto.ManagedLauncher, bool) {
	return p.n.managed.Launcher(launcher)
}
func (p terminalModelOps) CachedModels(launcher string) (proto.LauncherModels, bool) {
	return p.n.cachedLauncherModels(launcher, "claude")
}
func (p terminalModelOps) ProcessEffort(pid int) string {
	return launchers.ProcessEnv(pid)[assistantEffortEnv]
}
func (p terminalModelOps) CheckEffortPane(ctx context.Context, pane string) error {
	return p.n.terminalInput().Check(ctx, pane, p.n.cli("claude"), inputwire.SendOptions{ReadBox: true, BoxByCaller: true})
}
func (p terminalModelOps) StrayPicker(ctx context.Context, pane string) (bool, error) {
	return modelpool.CloseStrayPicker(ctx, effortKeys{p.n}, pane)
}
func (p terminalSessionGate) NotifyEffortChange(onlyOtherServing bool) {
	n := p.n
	if serving := n.books().Switches().Serving(); serving != nil {
		if !onlyOtherServing || serving != (switchConnection{n}) {
			serving.NotifySessionsSoon()
		}
	} else if !onlyOtherServing {
		n.notifySessionsSoon()
	}
}

// The terminal's mode controls can look blocked to herdr while the node drives them.
func (n *Node) driveModes(id string) func() {
	n.mu.Lock()
	n.settings.BeginDrive(id)
	n.mu.Unlock()
	return func() {
		n.mu.Lock()
		n.settings.EndDrive(id)
		n.mu.Unlock()
	}
}

func (p terminalModelOps) DriveEffort(ctx context.Context, id, pane, effort string) error {
	n := p.n
	defer n.driveModes(id)()
	return n.tuiSetEffort(ctx, pane, effort)
}
