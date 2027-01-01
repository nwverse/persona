package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// probeFor is the probe of a start of launcher under session id id, typed into a tab whose shells are shells.
func (n *Node) probeFor(ctx context.Context, id, launcher string, shells []string) *startProbe {
	program := launcher
	if _, ok := n.managed.Launcher(launcher); ok {
		program = n.bin
	}

	return newStartProbe(id, program, launcher, shells, func() bool { return n.launcherListed(ctx, launcher) })
}

// LauncherListed: the node has launcher (plain claude, a managed one, a runtime's, one its login shell lists; the
// list a minute old at most). A list that cannot be read says nothing: taken as listed.
func (n *Node) launcherListed(ctx context.Context, name string) bool {
	if name == "claude" || name == traexAgent {
		return true
	}
	if _, ok := n.managed.Launcher(name); ok {
		return true
	}
	if n.runtimes.LauncherRuntime(name) != nil {
		return true
	}
	list, err := n.launchers(ctx)
	return err != nil || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name })
}

// shellBackOrUnknown: the pane's host names only shells in front of it, or cannot say what is in front.
func (n *Node) shellBackOrUnknown(ctx context.Context, pane string) bool {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return true
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return true
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil || len(names) == 0 {
		return true
	}
	for _, name := range names {
		if !termherdr.PaneShellProgram(name) {
			return false
		}
	}
	return true
}

// A start types its command into a new tab whose shell is not the one the launchers were listed in (#1642): herdr's
// panes may run in a container whose ~/.bashrc returns early, another shell than the node's login shell, or a bash
// login shell that reads ~/.bash_profile. That shell answers the command it cannot run with a line of its own within
// a second, and claude never comes; without reading that line the start waited claudeStartWait and blamed a busy
// machine. shellMisses reads those lines, startProbe decides which of them ends the start, and how.

func newStartProbe(id, program, launcher string, shells []string, listed func() bool) *startProbe {
	shell := ""
	for _, sh := range shells {
		if sh == hostproc.WindowsGitBashShell {
			shell = "bash"
			break
		}
		if sh != "" { // herdr on Windows names none
			shell = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(sh), "-"), ".exe")
			break
		}
	}

	return &startProbe{anchor: id, program: program, launcher: launcher, paneShell: shell, listed: listed}
}

func (p *startProbe) Program() string { return p.program }

func (p *startProbe) PaneShell() string { return p.paneShell }

func (p *startProbe) File() string { return p.startFile }

func (p *startProbe) SetDialogs(bypass, decline bool) {
	p.acceptBypass, p.declineExternalImports = bypass, decline
}

func (p *startProbe) AcceptBypass() bool { return p.acceptBypass }

func (p *startProbe) DeclineExternalImports() bool { return p.declineExternalImports }

// startProbe is what waitReady looks for on a start's screen while claude has not come: the tab's shell saying it
// cannot run the start's command (#1642).
type startProbe struct {
	anchor    string // the session id, which the Typed command holds
	program   string // the command's first word: the launcher's name, or the personad of a managed one
	launcher  string // the launcher the start runs
	paneShell string // the shell the tab is thought to run (paneShells), when the line names none; "" unknown
	listed    func() bool
	// startFile is the start file the typed line sources ("" when the command was typed out), firstWord the typed
	// line's first word: the shell answering for either one did not take the line itself (rejects, #2570).
	startFile, firstWord string
	// acceptBypass: the start asked Claude for bypass itself (--permission-mode bypassPermissions, or a plan that goes on
	// in bypass), the user's choice in Persona, so waitReady accepts Claude Code's Bypass Permissions confirmation.
	acceptBypass bool
	// declineExternalImports is set for starts inside the node's disposable plugin worktrees.
	declineExternalImports bool
}

// typed has the probe know the line a start typed (termflow.Typed): the start file it sources and its first word.
func (p *startProbe) Typed(t *termflow.Typed) {
	if p == nil || t == nil {
		return
	}
	p.TypedLine(t.Path(), t.Line())
}

func (p *startProbe) TypedLine(path, line string) {
	p.startFile = path
	if f := strings.Fields(line); len(f) > 0 {
		p.firstWord = f[0]
	}
}

// rejects: m, a not-found line after the start's typed line, is the shell answering for that line with its head cut
// off: the start file itself (". " eaten, the file is not executable), or a tail of the line's first word ("nset"
// for "unset").
func (p *startProbe) rejects(m nodekit.ShellMiss) bool {
	if !m.AfterLast() {
		return false
	}
	if p.startFile != "" && (m.Word() == p.startFile || strings.Trim(m.Word(), `'"`) == p.startFile) {
		return true
	}
	return p.firstWord != "" && m.Word() != "" && len(m.Word()) < len(p.firstWord) && strings.HasSuffix(p.firstWord, m.Word())
}

// knows: word is a command the start's own line runs, which only that line's not-found line names in another language:
// the start's program, claude, the start file, or a tail of the typed line's first word (rejects).
func (p *startProbe) knows(word string) bool {
	switch {
	case word == p.program, filepath.Base(word) == "claude":
		return true
	case p.startFile != "" && word == p.startFile:
		return true
	}
	return p.firstWord != "" && len(word) < len(p.firstWord) && strings.HasSuffix(p.firstWord, word)
}

// MayBeRejected: the screen has a word of a POSIX shell's parse error or ends on a continuation prompt.

// MayBeRejected adds PowerShell's words for a start that typed the PowerShell handoff.
func (p *startProbe) MayBeRejected(screen string) bool {
	return p != nil && nodekit.MayBeRejected(screen, p.firstWord) || nodekit.MayBeRejected(screen, "")
}

// rejectedLine is the line of screen saying the shell did not take the start's typed line as it was ("" for none).
func (p *startProbe) RejectedLine(screen string) string {
	if p == nil {
		return ""
	}
	return nodekit.RejectedLine(screen, p.anchor, p.firstWord)
}

// verdict is what screen says of the start: the refusal it ends with (nil: none yet), and the last other not-found
// line after the command, for the timeout to name. shellBack says the tab's shell is back in front (or that the host
// cannot tell): a missing claude ends the start only then, since a launcher may go on after its first try.
func (p *startProbe) Verdict(screen string, shellBack func() bool) (refused error, other string) {
	if strings.HasSuffix(p.startFile, ".ps1") {
		marker := "__PERSONA_START_EXIT__:" + filepath.Base(p.startFile) + ":"
		if _, rest, ok := strings.Cut(screen, marker); ok && shellBack() {
			code, _, _ := strings.Cut(rest, "\n")
			return sessionexec.Refusal("launcher_failed", "The Windows Agent exited before becoming ready (exit "+strings.TrimSpace(code)+")", map[string]any{"launcher": p.launcher}), ""
		}
	}
	// `personad launch` found no program for a local launcher: its own line, after the typed command.
	if program, line, ok := nodekit.LocalProgramMiss(screen, p.anchor, p.launcher); ok {
		return sessionexec.Refusal(proto.CodeLauncherMissing, line, map[string]any{"launcher": p.launcher, "program": program}), ""
	}
	for _, m := range nodekit.ShellMisses(screen, p.anchor, p.knows, p.startFile) {
		switch {
		case p.rejects(m):
			return claude.NewLineRejected(m.Line()), ""
		case m.Word() == p.program:
			// The command itself: only it can print its own name back, wherever the line is (fish reprints the
			// command after its error).
			if p.launcher == "claude" {
				return p.refusal(proto.CodeClaudeMissing, m), ""
			}
			return p.refusal(proto.CodeLauncherMissing, m), ""
		case m.AfterLast() && filepath.Base(m.Word()) == "claude":
			if shellBack() {
				return p.refusal(proto.CodeClaudeMissing, m), ""
			}
		case m.AfterLast():
			other = m.Line() // an rc file's or PROMPT_COMMAND's noise, or a command the launcher runs first
		}
	}
	return nil, other
}

// startMissWhere is the refusal data's where of a start the tab's shell could not run: the error is the terminal's,
// not the launcher's as the login shell has it (the hub words it so, and launcher health keeps it apart).
const startMissWhere = "terminal"

// refusal is the coded start refusal of m (docs/protocol/protocol.md "Error body"): the hub says it in the user's language
// with the launcher, the shell that could not run it and the shell the launchers are listed in (apierr.explain). A
// launcher the node does not list either is plain launcher_missing: gone from the login shell too, not the terminal's.
func (p *startProbe) refusal(code string, m nodekit.ShellMiss) error {
	pane := m.Shell()
	if pane == "" {
		pane = p.paneShell
	}
	tab := "the new tab's shell" // "the new tab's shell (bash)"
	if pane != "" {
		tab += " (" + pane + ")"
	}
	if code == proto.CodeLauncherMissing && m.Kind() == nodekit.ShellMissNotFound && p.listed != nil && !p.listed() {
		return sessionexec.Refusal(code, fmt.Sprintf("%s has no command %s: it printed %q, and this computer does not list that launcher either "+
			"(removed, or renamed?)", tab, m.Word(), m.Line()), map[string]any{"launcher": p.launcher, "missing": m.Word(), "line": m.Line()})
	}
	lshell, rc := launchers.ShellInfo(loginShellProgram(), shellFlag("bash"))
	var msg string
	switch {
	case code == proto.CodeClaudeMissing && p.launcher != "claude":
		msg = fmt.Sprintf("launcher %s ran in the new tab, but %s cannot find %s: it printed %q. "+
			"Install Claude Code where that shell finds it, or put it on that shell's PATH", p.launcher, tab, m.Word(), m.Line())
	case code == proto.CodeClaudeMissing:
		msg = fmt.Sprintf("%s cannot find %s: it printed %q. Persona finds it from %s (%s); "+
			"install Claude Code where the terminal's shell finds it, or put it on that shell's PATH", tab, m.Word(), m.Line(), lshell, rc)
	case m.Kind() != nodekit.ShellMissNotFound:
		msg = fmt.Sprintf("%s cannot run %s, which starts launcher %s: it printed %q. "+
			"The terminal runs where that file is missing or cannot be run (a container, another user?)", tab, m.Word(), p.launcher, m.Line())
	default:
		msg = fmt.Sprintf("%s has no command %s: it printed %q. Persona lists launchers from %s (%s), "+
			"which has it; the terminal's shell reads other startup files (another shell, a container, or an rc file that returns early). "+
			"Define %s where the terminal's shell reads it, or add it to Persona as a model provider", tab, m.Word(), m.Line(), lshell, rc, p.launcher)
	}
	data := map[string]any{"launcher": p.launcher, "missing": m.Word(), "kind": m.Kind(), "line": m.Line(),
		"launcher_shell": lshell, "rc_file": rc, "where": startMissWhere}
	if pane != "" { // the hub says "the default shell" without it
		data["pane_shell"] = pane
	}
	return sessionexec.Refusal(code, msg, data)
}

// A start in an Orca tab does not take Orca's word that claude runs there (#10588). Orca names a pane's agent from a
// scan of the processes carrying its pane key, and when that cannot be read from its own agent row and terminal
// identity, which it keeps after the agent exits (hostorca.go); its terminal.send does not say whether the text reached
// the tab's shell either. A start whose line never arrived, in a tab showing nothing but empty prompts, was named claude
// there: it waited for claude's input box instead of the shell, ended as a Claude stall (agent_start_stalled), and never
// read the shell's answers (the not-found and parse-error lines of #1642 and #2570), which are read only while claude
// has not come. herdr names the program in front of the pane and stops once it exits (claudeGoneWait relies on that),
// and reports a line it could not send (pane_send_failed): starts on the other hosts keep the host's word.

// startNeedsEvidence: a start in a pane of h takes claude as come only with evidence of its own (claudeCame), and one
// whose line never showed there and never ran ends as not delivered (startNotDelivered).
func startNeedsEvidence(h host.Host) bool { return h != nil && h.Kind() == host.Orca }

// echoed: the start's typed line shows on screen, by the anchor it carries (startfile.StartLine).
func (p *startProbe) Echoed(shown string) bool {
	return p != nil && p.anchor != "" && strings.Contains(shown, p.anchor)
}

// ran: the tab's shell ran the start's line. Its start file is gone (the file removes itself first, startfile.StartScript); a
// command typed out has only its echo to go by.
func (p *startProbe) ran(shown string) bool {
	if p.startFile != "" {
		_, err := os.Stat(p.startFile)
		return errors.Is(err, fs.ErrNotExist)
	}
	return p.Echoed(shown)
}

// unread: the start's file is still there, so nothing of its line ran. false for a command typed out: unknown.
func (p *startProbe) Unread() bool {
	if p == nil || p.startFile == "" {
		return false
	}
	_, err := os.Stat(p.startFile)
	return err == nil
}

// claudeCame: the screen backs the host naming claude in the pane. Claude Code's own screen does, and so does the
// start's line having run with nothing on screen saying the shell could not run it. The echo alone does not: a line can
// sit unrun after the prompt (#5450), and one the shell answered for (a cut head, a command not found) shows it too.
func (p *startProbe) ClaudeCame(shown string) bool {
	if claudeShown(shown) {
		return true
	}
	return p.ran(shown) && !p.ShellErrorPossible(shown)
}

// claudeShown: shown is Claude Code's own: its banner, its input box, or one of its dialogs at the bottom.
func claudeShown(shown string) bool {
	return claude.InputBoxVisible(shown) || strings.Contains(shown, "Claude Code v") ||
		strings.Contains(shown, "Welcome to Claude Code") || screen.Choosing(shown)
}

func (p *startProbe) ShellErrorPossible(screen string) bool {
	return nodekit.MayHaveShellMiss(screen) || p.MayBeRejected(screen)
}
