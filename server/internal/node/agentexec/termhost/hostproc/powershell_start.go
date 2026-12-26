package hostproc

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
)

// Windows platform files classify PowerShell 7 separately from refused legacy shells.
const (
	WindowsPowerShellPane = "windows-powershell"
	WindowsCmdPane        = "windows-cmd"
	WindowsGitBashShell   = "windows-git-bash"
)

// WindowsPowerShellProgram reports whether a reported shell program is Windows PowerShell or PowerShell 7.
func WindowsPowerShellProgram(shell string) bool {
	shell = termhost.NormalizeShellName(shell)
	return shell == "powershell" || shell == "pwsh"
}

// windowsClassicShellKind selects the dispatch mode for the shells classic Herdr uses on Windows.
func windowsClassicShellKind(shell string) string {
	switch termhost.NormalizeShellName(shell) {
	case "pwsh":
		return WindowsPowerShellPane
	case "cmd", "powershell":
		return WindowsCmdPane
	case "bash", "sh":
		return WindowsGitBashShell
	default:
		return WindowsCmdPane
	}
}

// WindowsForegroundUsable says whether the foreground answer can select the pane shell: its
// innermost/last program is a shell the node knows.
func WindowsForegroundUsable(foreground []string) bool {
	return len(foreground) > 0 && termhost.IsWindowsShellProgram(foreground[len(foreground)-1])
}

// WindowsPaneShellDecision narrows the change to a host that names PowerShell and to a new
// classic-herdr pane.
func WindowsPaneShellDecision(classic bool, hostShell string, foreground []string, configShell string) []string {
	if hostShell != "" {
		return []string{windowsClassicShellKind(hostShell)}
	}
	if !classic {
		return []string{WindowsCmdPane}
	}
	if WindowsForegroundUsable(foreground) {
		return []string{windowsClassicShellKind(foreground[len(foreground)-1])}
	}
	if configShell != "" {
		return []string{windowsClassicShellKind(configShell)}
	}
	return []string{WindowsPowerShellPane}
}

// WindowsPaneShellError refuses cmd.exe and Git Bash before a start file or pane input can be produced.
func WindowsPaneShellError(shells ...string) error {
	if len(shells) > 0 && (shells[len(shells)-1] == WindowsCmdPane || WindowsGitBashPane(shells...)) {
		return errors.New("the Windows terminal must run PowerShell 7 (pwsh.exe); configure its default shell before starting an Agent")
	}
	return nil
}

// WindowsAdoptedPaneShells classifies the innermost shell before an adopted-pane start.
func WindowsAdoptedPaneShells(names []string) []string {
	if len(names) > 0 {
		return []string{windowsClassicShellKind(names[len(names)-1])}
	}
	return names
}

// PowerShellPane reports only the singleton sentinel made by WindowsPaneShellDecision or
// WindowsAdoptedPaneShells.
func PowerShellPane(shells ...string) bool {
	return len(shells) == 1 && shells[0] == WindowsPowerShellPane
}

// WindowsGitBashPane reports whether shells is the singleton Windows Git Bash sentinel.
func WindowsGitBashPane(shells ...string) bool {
	return len(shells) == 1 && shells[0] == WindowsGitBashShell
}

// PowerShellQuote makes s one single-quoted PowerShell string. Backslashes, dollars, backticks and
// operators are literal inside single quotes. PowerShell recognizes ASCII apostrophes and four
// Unicode single-quote variants as delimiters; double each one to keep it literal.
func PowerShellQuote(s string) string {
	return "'" + strings.NewReplacer(
		"'", "''",
		"‘", "‘‘",
		"’", "’’",
		"‚", "‚‚",
		"‛", "‛‛",
	).Replace(s) + "'"
}

// PowerShellStartLine invokes the private PowerShell script with a short line.
// The anchor identifies command consumption without embedding the full Agent command.
func PowerShellStartLine(bash, path, anchor string) string {
	_ = bash
	line := "& " + PowerShellQuote(path)
	if anchor != "" {
		line += "; $null = " + PowerShellQuote(anchor)
	}
	return line
}
