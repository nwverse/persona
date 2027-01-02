package classic

import (
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// OtherAgentCommand is the launcher's command line, with the first message as its argument (TypedArg), for a pane whose
// shell is shells.
func OtherAgentCommand(launcher, resume, prompt string, shells ...string) string {
	cmd := launcher
	if resume != "" {
		cmd += " resume " + hostproc.LocalShellQuote(resume)
	}
	if prompt != "" {
		cmd += " " + hostproc.LocalShellQuote(TypedArg(prompt, shells...))
	}
	return cmd
}

// TypedArg is text to quote on a command line that may be typed into the shell (typedstart.go), whose line editor acts
// on keys inside quotes too: its controls inert (^U or ^C would edit the line), a tab as a space (it completes the
// quoted word, closes the quote and leaves the rest to the shell), and outside the sh family (takesAssign) a line
// break as a space (csh ends the command at one, quote open or not). The classic Windows Git Bash mode also writes
// its argument into a Bash-readable start file, where line breaks stay literal.
func TypedArg(text string, shells ...string) string {
	text = strings.ReplaceAll(sessionexec.InertControls(text, host.InertEscape), "\t", " ")
	if !hostproc.PowerShellPane(shells...) && !hostproc.WindowsGitBashPane(shells...) && !TakesAssign(shells...) {
		text = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(text)
	}
	return text
}
