package node

import (
	"context"
	"os/exec"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// herdr host wiring for the extracted execution-domain cores in
// agentexec/termhost/herdr. The Herdr package must not import internal/node, so
// the node supplies its PATH/shell/quoting resolvers through package hooks and
// the small launcher Deps port. This file is the single adapter seam.

func init() {
	// Extra PATH tool directories (hub extra_path + version-manager shims).
	herdr.ToolDirsFn = herdrToolDirs
	// Quote a program for the clean login shell (osproc.ShellQuote).
	herdr.ShellQuoteFn = shellQuote
	// Windows PowerShell 7 verification before writing a restore script. The
	// indirection reads the node var at call time so tests that swap
	// powerShellStartShell are seen by the core (a direct value copy would not).
	herdr.PowerShellStartShell = func() (string, error) { return powerShellStartShell() }
}

// herdrBinaryDeps adapts the node's login-shell/path resolution to the binary
// resolver port. It needs no Node state: the helpers are package functions.
type herdrBinaryDeps struct{}

func (herdrBinaryDeps) LoginShellCommand(ctx context.Context, script string) *exec.Cmd {
	return loginShell(ctx, script)
}

func (herdrBinaryDeps) LocalCommandPath(command string) string {
	return localCommandPath(command)
}

var _ herdr.BinaryDeps = herdrBinaryDeps{}

// herdrLaunchDeps is the fuller launcher port bound to a Node for logging and
// tool directories.
type herdrLaunchDeps struct{ n *Node }

func (d herdrLaunchDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }
func (d herdrLaunchDeps) ToolDirs(home string) []string   { return herdrToolDirs(home) }
func (d herdrLaunchDeps) LoginShellCommand(ctx context.Context, script string) *exec.Cmd {
	return loginShell(ctx, script)
}
func (d herdrLaunchDeps) LocalCommandPath(command string) string { return localCommandPath(command) }

var _ herdr.LaunchDeps = herdrLaunchDeps{}

// herdrWatchDeps adapts the Node registry/state to the Herdr subscription loop.
type herdrWatchDeps struct{ n *Node }

func (d herdrWatchDeps) Watcher() host.Watcher {
	w, _ := d.n.hosts.Get(host.Herdr).(host.Watcher)
	return w
}

func (d herdrWatchDeps) LivePanes() []string              { return d.n.livePanes() }
func (d herdrWatchDeps) PaneRef(pane string) host.PaneRef { return d.n.hosts.Ref(pane) }
func (d herdrWatchDeps) Logf(format string, args ...any) {
	d.n.logger.Printf(format, args...)
}

var _ herdr.HerdrWatchDeps = herdrWatchDeps{}
