//go:build !windows

package herdr

import (
	"context"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// AdoptedPaneShells keeps an adopted pane's programs as they are on Unix: a pwsh there gets the command typed as
// before, and no Git Bash handoff. A var for tests, which put Windows' windowsAdoptedPaneShells in its place.
var AdoptedPaneShells = func(names []string) []string { return names }

// PaneShellProgram is host.ShellProgram on Unix: whether a program in front of a pane is its shell (shellBackOrUnknown).
// A var for tests, which put Windows' windowsShellProgram in its place.
var PaneShellProgram = host.ShellProgram

// FreshPaneShells resolves the shell that reads a new pane's typed line. A classic herdr pane's original shell
// can run another shell while reading startup files. When the pane shell is unknown, use herdr's configured default.
// Other hosts keep their existing fallback: herdr's terminal configuration does not describe their panes.
func FreshPaneShells(ctx context.Context, home string, launch host.Launcher, created *host.Created) []string {
	if created.Shell != "" {
		return []string{created.Shell}
	}
	if created.Pane.Kind == host.Herdr {
		if h, ok := launch.(interface {
			PaneShellName(context.Context, host.PaneRef) string
		}); ok {
			if shell := h.PaneShellName(ctx, created.Pane); host.ShellProgram(shell) {
				return []string{shell}
			}
		}
		if shell := herdr.TerminalDefaultShell(home); shell != "" {
			return []string{shell}
		}
	}
	return []string{PaneShell()}
}
