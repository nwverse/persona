// Package startfile prepares the short command a pane can accept before
// its shell has taken the terminal out of canonical mode.
//
//persona:layer application
package startfile

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/osproc"
)

// A start types its command into a fresh pane a moment after the tab is made, often before the shell's line editor
// has taken the terminal: until then the tty is in canonical mode, whose line limit is 1024 bytes on macOS
// (MAX_CANON), and herdr refuses a longer line up front (pane_send_failed). The whole command — the unset of the
// assistant's environment, PERSONA_HOME, HERDR_AGENT, a managed launcher's flags, the first message — is often longer
// (#2022). herdr-core pastes it into the same canonical tty, and Orca writes it there as is: past 1024 bytes the rest
// and the Enter are dropped and the line sits unrun at the prompt (#5450). So in a herdr, herdr-core or Orca pane
// whose shell can source a file, the node writes the command to a file only the user can read and types `. <file>`:
// the shell runs the same command as if typed (a launcher that is an alias or a function still works), and the file
// removes itself first. Other hosts get the command typed as before.

// StartScriptPrefix names the files a start writes in the node's directory.
const StartScriptPrefix = "agent-start-"

// StartScript is the start file at path that runs cmd: it removes itself, then runs cmd. prelude, when not empty, runs
// first (startPrelude).
func StartScript(path, cmd, prelude string) string {
	return prelude + "command rm -f -- " + osproc.ShellQuote(path) + "\n" + cmd + "\n"
}

// startPrelude is the line a start file runs before the command, for a pane that needs one, else "". Sourcing a file
// makes fish read it non-interactively (reader/reader.rs: `is_interactive = fd == STDIN_FILENO && isatty(STDIN_FILENO)`),
// and fish's default `status job-control interactive` then keeps each job of it in fish's own process group without
// handing it the terminal (parse_execution.rs setup_group → JobGroup::create). The agent runs, but the terminal's
// foreground group stays fish's. herdr-core reads exactly that group (platform/unix.rs `tcgetpgrp`, foreground.rs),
// so it names the shell in front and no agent in the pane, and a start waits for a claude that never shows.
// `full` gives the job its own group and the terminal, as bash's `.` already does. Only herdr-core is given it: the
// other hosts do not read the foreground group, and their fish panes keep the shell's own job-control setting.
func (n Shell) Prelude(shells ...string) string {
	if !n.core {
		return ""
	}
	for _, s := range shells {
		if strings.TrimPrefix(filepath.Base(s), "-") == "fish" {
			return "status job-control full\n"
		}
	}
	return ""
}

// StartLine is what is typed into a pane whose shell is shells to run the start file at path: `source` in fish, `.`
// elsewhere. A start's anchor (its session id, which startProbe finds the echo of the typed command by) follows as a
// word of a no-op: the file's path does not hold it, and the shell's not-found lines for the file's command start with
// that path (shellMisses skips the lines that hold the anchor).
func StartLine(path, anchor string, shells ...string) string {
	line := ". " + osproc.ShellQuote(path)
	for _, s := range shells {
		if strings.TrimPrefix(filepath.Base(s), "-") == "fish" {
			line = "source " + osproc.ShellQuote(path)
		}
	}
	if anchor != "" {
		line += " && true " + osproc.ShellQuote(anchor)
	}
	return line
}

// StartLineChoice is the line typed for cmd: cmd itself when the pane cannot use a start file, the POSIX source line
// for a shell that can, or a native PowerShell script invocation on Windows.
func StartLineChoice(cmd, path, anchor, bash string, useStartFile bool, shells ...string) string {
	if !useStartFile {
		return cmd
	}
	if hostproc.PowerShellPane(shells...) {
		return hostproc.PowerShellStartLine(bash, path, anchor)
	}
	return StartLine(path, anchor, shells...)
}

// WriteStartScript writes the start file for cmd in dir (0600; dir made 0700 when missing) and returns its path.
// prelude runs before cmd (startPrelude; "" for none).
func WriteStartScript(dir, cmd, prelude string) (string, error) {
	path, _, err := WriteStartScriptContent(dir, cmd, prelude, nil)
	return path, err
}

// WriteStartScriptContent is WriteStartScript that also returns the exact bytes written, so a failed start can
// preserve the script after its first line and done() delete it (#21297).
func WriteStartScriptContent(dir, cmd, prelude string, unset []string, shells ...string) (string, []byte, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	ext := ".sh"
	if hostproc.PowerShellPane(shells...) {
		ext = ".ps1"
	}
	f, err := os.CreateTemp(dir, StartScriptPrefix+"*"+ext)
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	content := []byte(StartScript(path, cmd, prelude))
	if hostproc.PowerShellPane(shells...) {
		content = []byte(hostproc.PowerShellStartScript(path, cmd, prelude, unset))
	}
	_, err = f.Write(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", nil, err
	}
	return path, content, nil
}

func CDThen(dir, cmd string, shells ...string) string {
	if hostproc.PowerShellPane(shells...) {
		return "Set-Location -LiteralPath " + hostproc.PowerShellQuote(dir) + "; " + cmd
	}
	sep := " && "
	for _, sh := range shells {
		switch strings.TrimPrefix(filepath.Base(sh), "-") {
		case "nu", "elvish":
			sep = "; "
		}
	}
	return "cd " + osproc.ShellQuote(dir) + sep + cmd
}

// Shell owns host-specific script syntax. A native launch has already
// consumed its script and must never receive an extra line.
type Shell struct {
	dir          string
	unset        []string
	source, core bool
}

func New(launch host.Launcher, dir string, unset []string, source bool) Shell {
	_, core := launch.(*termherdr.CoreHost)
	return Shell{dir, unset, source, core}
}

func (Shell) Native(ctx context.Context) (string, []byte, bool) {
	if p := termherdr.CoreProgramFromContext(ctx); p != nil {
		return p.StartFile(), p.Script(), true
	}
	return "", nil, false
}

// UsesFile keeps full commands in native script files and types a short invocation.
func (n Shell) UsesFile(shells ...string) bool {
	return n.dir != "" && (hostproc.PowerShellPane(shells...) ||
		n.source && classic.TakesAssign(shells...))
}

// Prepare resolves the platform shell and writes the private script before
// the workspace is marked dispatched. No terminal operations happen here.
func (n Shell) Prepare(cmd, anchor, root, scope string, shells ...string) (line, path string, content []byte, err error) {
	if err := hostproc.WindowsPaneShellError(shells...); err != nil {
		return "", "", nil, err
	}
	if root != "" {
		cmd = CDThen(root, cmd, shells...)
	}
	if !n.UsesFile(shells...) {
		return cmd, "", nil, nil
	}
	bash := ""
	if hostproc.PowerShellPane(shells...) {
		bash, err = termherdr.PowerShellStartShell()
		if err != nil {
			return "", "", nil, err
		}
	}
	path, content, err = WriteStartScriptContent(n.dir, cmd, n.Prelude(shells...)+scope, n.unset, shells...)
	if err != nil {
		return "", "", nil, err
	}
	return StartLineChoice(cmd, path, anchor, bash, true, shells...), path, content, nil
}
