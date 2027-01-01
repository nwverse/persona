package herdr

import (
	"context"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// PaneShell: herdr on Windows does not read HERDR_AGENT, so nothing types it.
var PaneShell = func() string { return "" }

// RestoreShells selects PowerShell 7 for Windows restore scripts.
var RestoreShells = WindowsRestoreShells

// AdoptedPaneShells / PaneShellProgram are the Windows shell classification
// seams used by panes_actions.go and shellmiss.go.
var AdoptedPaneShells = hostproc.WindowsAdoptedPaneShells

var PaneShellProgram = termhost.IsWindowsShellProgram

// FreshPaneShells resolves a new pane. Only classic herdr gets foreground/config
// detection and a PowerShell default.
func FreshPaneShells(ctx context.Context, home string, launch host.Launcher, created *host.Created) []string {
	classic := created.Pane.Kind == host.Herdr
	if created.Shell != "" || !classic {
		return hostproc.WindowsPaneShellDecision(classic, created.Shell, nil, "")
	}
	var foreground []string
	if f, ok := launch.(host.ForegroundNamer); ok {
		if names, err := f.PaneForeground(ctx, created.Pane); err == nil {
			foreground = names
		}
	}
	if hostproc.WindowsForegroundUsable(foreground) {
		return hostproc.WindowsPaneShellDecision(true, "", foreground, "")
	}
	return hostproc.WindowsPaneShellDecision(true, "", foreground, herdr.TerminalDefaultShell(home))
}
