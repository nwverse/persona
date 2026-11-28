//go:build !windows

package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// adoptedPaneShells keeps an adopted pane's programs as they are on Unix: a pwsh there gets the command typed as
// before, and no Git Bash handoff. A var for tests, which put Windows' windowsAdoptedPaneShells in its place.
var adoptedPaneShells = func(names []string) []string { return names }

// freshPaneShells resolves the shell that reads a new pane's typed line. A classic herdr pane's innermost foreground
// shell is the live answer; when that is unavailable, its configured default_shell still outranks the node's login shell.
// Other hosts keep their existing fallback: herdr's terminal configuration does not describe their panes.
func (n *Node) freshPaneShells(ctx context.Context, launch host.Launcher, created *host.Created) []string {
	if created.Shell != "" {
		return []string{created.Shell}
	}
	if created.Pane.Kind == host.Herdr {
		if f, ok := launch.(host.ForegroundNamer); ok {
			if names, err := f.PaneForeground(ctx, created.Pane); err == nil && len(names) > 0 {
				if shell := names[len(names)-1]; shellProgram(shell) {
					return []string{shell}
				}
			}
		}
		if shell := herdr.TerminalDefaultShell(n.home); shell != "" {
			return []string{shell}
		}
	}
	return []string{herdrPaneShell()}
}
