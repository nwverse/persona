package node

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	herdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	classicherdr "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// When herdr's server restarts it restores its panes and, once a client attaches, resumes the agents in them with its
// built-in command: a bare `claude --resume <id>` (session.resume_agents_on_restore, on by default). For a Claude
// Persona started that drops everything Persona started it with — the launcher (a gateway's credentials: the
// session silently moved to another account), --settings, --mcp-config, Persona's hooks — and a session without a
// transcript stopped at Claude's login screen (#1879).
//
// herdr v0.9.5 has no per-pane switch to turn its resume off, but it takes a per-pane resume command: when herdr
// detects the agent process in the pane (or a reporter claims an unrecognized one), pane.report_agent_session may
// attach resume_argv, and herdr runs that instead of its built-in one, only for that pane — without holding lifecycle
// authority on panes herdr detects itself, so herdr's screen and OSC detection still decides agent_status (#4657).
// Every Agent Persona starts in herdr gets `eval "<the command Persona starts it with, --resume <id>>"`, typed into
// the restored pane's shell like herdr's own (so ~/.zshrc launchers work); a PowerShell pane on Windows gets the same
// command handed to Git Bash instead (powerShellResumeArgv, #9853). Agents that the user starts in a terminal
// are never touched: herdr resumes them as before. The user's herdr config is not changed. herdr keeps the command
// across later session reports with another id (checked against v0.9.5), so a Claude that moved to a new session
// (/clear) is reported again from its SessionStart hook. herdr before 0.9.2 answers the report ok and drops
// resume_argv: on such a server nothing is reported, the node says once why, and a new server (an upgrade) is told
// (#11792). An Agent such a restart resumed bare is listed off its launcher (offlauncher.go).

// resumeSource is the reporter Persona sends resume_argv as (a custom source: herdr's own integration keeps its own).
const resumeSource = herdr.ResumeSource

// agentLaunch is what an agent in a pane was started with, to start it again the same way. The shape lives in the
// execution-domain core (the exported Launch name aliases its unexported record); the node keeps the historical
// package name so every launch map and call site is unchanged.
type agentLaunch = herdr.Launch

type claudeLaunch = agentLaunch

// claudeCommandLine is the command that starts Claude for spec with args (--session-id / --resume …, mode flags),
// quoting with q. The body lives in the execution-domain core (herdr.ClaudeCommandLine).
func (n *Node) claudeCommandLine(spec claudeLaunch, args string, q func(string) string) string {
	return herdr.ClaudeCommandLine(resumeBuildDeps{n: n}, spec, args, q)
}

func withDispatchReadonlyEnv(cmd string, readonly bool) string {
	if readonly {
		return localEnvironment(nodeclient.DispatchReadonlyEnv, "1", cmd)
	}
	return cmd
}

// dquote quotes s for a POSIX shell without apostrophes (herdr refuses them in
// resume_argv); the faithful body lives in termhost/herdr/resume_core.go.
var dquote = herdr.Dquote

// claudeResumeArgv is the resume_argv of a Claude Persona started: its start command with --resume id (resumeArgv),
// herdr told it is Claude as at the start (resumeHerdrAgent), with the node's directory and without the assistant's
// environment (agentenv.go). ok is false when herdr would refuse the command (a path with an apostrophe in the eval
// line, resumeSayable; see powerShellResumeArgv for a PowerShell pane).
//
// It resumes in spec.Mode, the permission mode Persona started it in or last saw it in (followClaudeResumeMode), so a
// herdr restart does not drop a bypassPermissions start back to the profile's default (#18250). Claude Code shows its
// Bypass Permissions confirmation only until the profile has accepted it once, which the start did (acceptBypass) on
// the same launcher and profile the resume uses; a profile reset since leaves the confirmation on screen at its
// "No, exit" default, which nothing presses: the resume never enters bypass without the owner.
func (n *Node) claudeResumeArgv(spec claudeLaunch, id string) (argv []string, ok bool) {
	return herdr.ClaudeResumeArgv(resumeBuildDeps{n: n}, spec, id)
}

// resumeArgv is the resume_argv that runs command, quoted with the q it is given, in the shell herdr opens the
// restored pane with (herdrRestoreShells). A PowerShell pane on Windows gets powerShellResumeArgv; every other shell
// gets `eval "<command>"` (dquote), exactly the line it got before. The body lives in herdr.ResumeArgv.
func (n *Node) resumeArgv(command func(q func(string) string) string) (argv []string, ok bool) {
	return herdr.ResumeArgv(resumeBuildDeps{n: n}, command)
}

// windowsRestoreShells selects only PowerShell 7 for Windows restore scripts.
// A config naming a legacy shell cannot register a POSIX eval fallback.
func windowsRestoreShells(home string) []string {
	return windowsPaneShellDecision(true, "", nil, classicherdr.TerminalDefaultShell(home))
}

// powerShellResumeArgv registers a retained private script with a short, Herdr-safe
// invocation. The script writer lives in termhost/herdr/resume_core.go; the node
// wires its live PowerShell-shell resolver through herdr.PowerShellStartShell.
var (
	powerShellResumeArgv   = herdr.PowerShellResumeArgv
	powerShellResumeArgvIn = herdr.PowerShellResumeArgvIn
)

// maxResumeArgv is herdr's limit on a resume_argv's total length (agent_resume.rs, v0.9.5).
const maxResumeArgv = herdr.MaxResumeArgv

// resumeArgvMinHerdr is the first herdr that keeps a reported resume_argv. An older
// server answers the report ok and drops the field, so its restart resumes the agent
// with herdr's bare `claude --resume <id>` (#11792).
var resumeArgvMinHerdr = herdr.ResumeArgvMinHerdr

// herdrDropsResume reports whether a server naming a version is older than
// resumeArgvMinHerdr; the parser and gate live in the core.
var herdrDropsResume = herdr.DropsResume

// resumeSayable reports whether herdr takes cmd as eval's argument; the rule
// lives in termhost/herdr/resume_core.go.
var resumeSayable = herdr.Sayable

// Keep alias credentials out of herdr's persisted command. A restore reads the
// launcher's words again and hands them to the same resolver as a file-based start.
// q quotes for the shell the restore line runs in (resumeArgv).
func (n *Node) herdrCodexLauncher(name string, q func(string) string) string {
	launcherCache.Lock()
	words := launcherCache.codex[name]
	launcherCache.Unlock()
	if len(words) == 0 {
		if _, managed := n.managedLauncher(name); managed {
			return q(n.bin) + " launch " + q(name)
		}
		if name == "codex" {
			return "codex" // codex-start resolves the stock CLI even before discovery
		}
	}
	if name == "codex" && len(words) == 1 && (words[0] == "codex" || filepath.IsAbs(words[0])) {
		return q(words[0])
	}
	// Rediscover custom launcher words in the marked shell on restore.
	return "--launcher " + q(name)
}

func herdrCodexRestore(args []string) (codexStartFile, error) {
	if len(args) >= 2 && args[0] == "--launcher" {
		name := args[1]
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		env := append(codexPaneEnv(&herdrHost{}), codexStartMarker)
		out, err := scanLaunchers(ctx, env...)
		if err != nil {
			return codexStartFile{}, err
		}
		_, launchers, _, _ := mergeLaunchers(string(out))
		words := launchers[name]
		if len(words) == 0 {
			if name != "codex" {
				return codexStartFile{}, fmt.Errorf("%s Codex launcher %q not found", codexStartError, name)
			}
			words = []string{"codex"} // a function or PATH entry only the marked shell sees
		}
		args = append(words, args[2:]...)
	}
	return codexStartFile{Argv: args, Agent: herdrAgentName("codex")}, nil
}

// agentResumeArgv is the resume_argv for an agent Persona started (Claude, Codex, a compatible CLI, pi, the Cursor
// CLI, the Antigravity CLI). A Codex, and a work agent herdr detects, gets HERDR_AGENT like Claude. A work agent's
// command keeps its model and effort overrides. Pi names its session, omp requires its session file, agy adds a
// verified conversation ID when available, and Cursor adds `--resume <uuid>` once linked to a native conversation.
func (n *Node) agentResumeArgv(spec agentLaunch, id string) (argv []string, ok bool) {
	return herdr.AgentResumeArgv(resumeBuildDeps{n: n}, spec, id)
}

// resumeHerdrAgent is the HERDR_AGENT in front of a resume_argv (hostherdr.go): herdr types the argv into the shell it
// opens the restored pane with (herdrPaneShell), so only when that shell takes `VAR=val cmd`. herdr on Windows does
// not read it, and herdrPaneShell names no shell there, so a PowerShell pane's Git Bash handoff carries none either.
func resumeHerdrAgent(kind string) string {
	if !takesAssign(herdrPaneShell()) {
		return ""
	}
	return herdrAgentName(kind)
}

// holdResume gives herdr the pane's resume command and remembers how the pane's Claude was started, for a later
// SessionStart with another session id. Hosts other than herdr: nothing to do. Failures are logged: the start
// itself went through.
func (n *Node) holdResume(ctx context.Context, launch host.Launcher, pane, id string, spec claudeLaunch) {
	h, ok := launch.(*herdrHost)
	if !ok || h.Client() == nil {
		return
	}
	herdr.HoldResume(resumeBuildDeps{n: n}, ctx, h, pane, id, spec)
}

// reportResume gives herdr the resume command of the agent Persona started in pane.
// The ordering, per-pane turn-taking, launch-record arbitration and fail-closed
// hook refusal live in agentexec/termhost/herdr.ReportResume; this is the Node
// binding that supplies the shared state and host seams.
func (n *Node) reportResume(ctx context.Context, h *herdrHost, pane string, spec claudeLaunch) {
	herdr.ReportResume(resumeBuildDeps{n: n}, ctx, h, pane, spec)
}

// resumeOnSessionStart follows a Persona-started Claude to its new session (/clear, /resume in it): herdr would
// otherwise resume the old one after a restart. The state move and background report live in the core service.
func (n *Node) resumeOnSessionStart(pane, id string) {
	herdr.ResumeOnSessionStart(resumeBuildDeps{n: n}, pane, id, validID)
}

// reportCursorResumeMove updates herdr's resume command and Persona tab marker after a Persona-started Cursor pane
// links to its native conversation (`cursor-cli-<uuid>`) or moves to another conversation (`/new`, `/resume`).
func (n *Node) reportCursorResumeMove(pane, prevID, id string, spec agentLaunch) {
	herdr.ReportCursorResumeMove(resumeBuildDeps{n: n}, pane, prevID, id, spec, cursor.EIsCursorSessionID)
}

// backfillResume gives herdr the resume command of Persona-started agents found running in herdr that have none from
// this node yet. The planning pass and background settings/report work live in herdr.Backfill; the Node only resolves
// the live classic host and classifies Cursor ids.
func (n *Node) backfillResume(agents []host.Agent) {
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil {
		return
	}
	herdr.Backfill(resumeBuildDeps{n: n}, agents, h, cursor.EIsCursorSessionID)
}

// agyBackfillMode is the historical node name for the pure mode decider; the body is herdr.AgyBackfillMode.
func agyBackfillMode(kind, mode string) string { return herdr.AgyBackfillMode(kind, mode) }

// backfillMode is the historical sessionState-shaped wrapper around herdr.BackfillMode.
func backfillMode(kind string, st sessionState) string {
	return herdr.BackfillMode(kind, st.AppMode, st.AppModeExplicit, st.DispatchReadonly, validModes(st.AppMode, "") == nil)
}

// backfillPlanThen is the historical sessionState-shaped wrapper around herdr.BackfillPlanThen.
func backfillPlanThen(kind string, st sessionState) string {
	return herdr.BackfillPlanThen(kind, st.PlanThen, st.DispatchReadonly)
}

// followClaudeResumeMode is the Node binding for herdr.FollowClaudeResumeMode; the launch-map arbitration and report
// live in the core.
func (n *Node) followClaudeResumeMode(id, mode string, pick bool) {
	herdr.FollowClaudeResumeMode(resumeBuildDeps{n: n}, id, mode, pick)
}

// noteAgyConversationMode is the Node binding for herdr.NoteAgyConversationMode; the companion-row build stays here.
func (n *Node) noteAgyConversationMode(paneSessionID, conversation, mode string) {
	herdr.NoteAgyConversationMode(resumeBuildDeps{n: n}, paneSessionID, conversation, mode)
}

// resumeLocks is the per-pane report turn-taker; the body lives in the
// execution-domain core (termhost/herdr/resume_core.go).
type resumeLocks = herdr.ResumeLocks
