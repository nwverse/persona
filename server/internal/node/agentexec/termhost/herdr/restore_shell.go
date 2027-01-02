package herdr

import (
	classicherdr "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// WindowsRestoreShells selects only PowerShell 7 for Windows restore scripts;
// a config naming a legacy shell cannot register a POSIX eval fallback.
func WindowsRestoreShells(home string) []string {
	return hostproc.WindowsPaneShellDecision(true, "", nil, classicherdr.TerminalDefaultShell(home))
}
