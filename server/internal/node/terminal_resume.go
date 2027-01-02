package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	codexpolicy "github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover/codexhandoff"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// resumed is what a Claude session that is not running is resumed with: the directory, launcher and model it was
// started with, the modes it ran in and its title as the tab's name.
type resumed struct {
	cwd, launcher, mode, effort, tab    string
	taskID, workspaceID, workspaceLabel string
	execution                           modelExecution
}

func (n *Node) transcriptMeta(p string) (start, cwd, title string, ok bool) {
	if p == "" {
		return "", "", "", false
	}
	if fi, err := os.Stat(p); err == nil {
		m := n.metadata().Read(p, fi)
		return m.Tail().Start, m.Tail().Cwd, m.Tail().Title, true
	}
	return "", "", "", false
}

func (n *Node) claudePinsOtherProfile(launcher, profile string) bool {
	m, hasManaged := n.managed.Launcher(launcher)
	managedDir, hasDir := "", false
	if hasManaged {
		managedDir, hasDir = modelswitch.ProviderEnv(m, "", "", false)["CLAUDE_CONFIG_DIR"]
	}
	return claude.LauncherPinsOtherProfile(launcher, profile, n.home, managedDir, hasManaged, hasDir, n.cachedLaunchers(), nodeassistant.SameScopePath)
}

// resumeWith is how a Claude session that is not running comes back, by a message (send) or by a start that resumes
// it and leaves these out (session.start, fillResume).
func (n *Node) resumeWith(id string, opts inputwire.SendOptions) resumed {
	st, _ := n.state.Get(id)
	r := resumed{cwd: st.Cwd(), tab: n.resumeTabName(id), taskID: st.TaskID(), workspaceID: st.WorkspaceID(), workspaceLabel: st.WorkspaceLabel()}
	if r.taskID == "" {
		r.taskID, r.workspaceID, r.workspaceLabel = string(opts.TaskID), string(opts.WorkspaceID), opts.WorkspaceLabel
	}
	r.launcher, r.execution = n.resumeLauncher(st, id, opts)
	r.execution.Source, r.execution.EnforceReadonly, r.execution.Visitor, r.execution.SkipLiveReplies = st.ModelSource(), st.DispatchReadonly(), r.execution.Visitor || st.Visitor(), st.SkipLiveReplies()
	if filepath.IsAbs(st.ConfigDir()) && !n.isAssistantSession(id) {
		r.execution.ConfigDir = st.ConfigDir()
	}
	r.cwd, r.execution.ConfigDir = claude.ResolveResume(n.claudeTranscript(id, true), n.TranscriptPath(id), n.home, r.launcher, r.cwd, r.execution.ConfigDir, n.isAssistantSession(id), n.transcriptMeta, n.claudePinsOtherProfile, sessionassistant.ClaudeProjectName, nodeassistant.SameScopePath)
	r.mode, r.effort = n.modesOf(id)
	return r
}

// fillResume: a start that resumes a Claude session that is not running (the app's Resume Session, #4328) keeps what
// the session ran with for whatever the start leaves out (asked), as a message that resumes it does; before, it ran
// on the launcher's default model and wrote that over the one the session remembered. The model comes along only
// with the launcher it was picked for. A Codex thread resumes its own way (codexhandoff/resume.go), and a running session is
// not started again: both keep what was asked. A TRAE CLI session gets only its launcher, directory and task
// (traexResumeWith): without them a bare Resume (the web's sends only the id) would start Claude Code on its id.
func (n *Node) fillResume(id string, asked resumed) resumed {
	if !validID(id) {
		return asked
	}
	if a, live := n.agent(id); live && !(a.Agent == "claude" && n.paneProcessStopped(context.Background(), id, a.PaneID)) {
		return asked
	}
	return n.fillStoredResume(id, asked)
}

// fillStoredResume fills missing options from the stopped session's history.
// A Codex thread loads its own options when its launcher resumes it.
func (n *Node) fillStoredResume(id string, asked resumed) resumed {
	if n.identityReader().Path(id) != "" {
		return asked
	}
	r := n.resumeWith(id, inputwire.SendOptions{})
	if n.traexPath(id) != "" {
		r = n.traexResumeWith(id)
	}
	out := asked
	if out.execution.Source.Role == "" {
		out.execution.Source = r.execution.Source
	}
	out.launcher = cmp.Or(asked.launcher, r.launcher)
	if out.launcher == r.launcher && asked.execution.Model == "" && asked.execution.Fingerprint == "" {
		out.execution.Model, out.execution.Fingerprint = r.execution.Model, r.execution.Fingerprint
	}
	out.execution.ConfigDir = agentexec.KeepConfigDirOnSwitch(out.launcher, r.launcher, out.execution.ConfigDir, r.execution.ConfigDir, n.claudePinsOtherProfile)
	// Plain claude the start did not ask for is resumeLauncher's guess; the sign-in gate says so if it refuses.
	out.execution.launcherGuessed = asked.launcher == "" && r.execution.launcherGuessed
	out.execution.EnforceReadonly, out.execution.SkipLiveReplies = asked.execution.EnforceReadonly || r.execution.EnforceReadonly, asked.execution.SkipLiveReplies || r.execution.SkipLiveReplies
	out.cwd, out.mode, out.effort, out.tab, out.taskID = cmp.Or(asked.cwd, r.cwd), cmp.Or(asked.mode, r.mode), cmp.Or(asked.effort, r.effort), cmp.Or(asked.tab, r.tab), cmp.Or(asked.taskID, r.taskID)
	out.workspaceID, out.workspaceLabel = agentexec.MergeResumeWorkspace(out.taskID, r.taskID, asked.workspaceID, r.workspaceID, asked.workspaceLabel, r.workspaceLabel)
	return out
}

// traexResumeWith pins a stopped TRAE session's identity for a bare Resume (the web's sends only the id): without the
// launcher the generic resume guess would name Claude and the request would be misrouted. The active TRAE start itself
// is retired and refused by the terminal/resume gates; this descriptor keeps the family closed so the refusal is
// reported as TRAE rather than launching another agent. Its directory and title still come from the read-only history.
func (n *Node) traexResumeWith(id string) resumed {
	st, _ := n.state.Get(id)
	r := resumed{launcher: cmp.Or(st.Launcher(), traexAgent), cwd: st.Cwd(), taskID: st.TaskID(), workspaceID: st.WorkspaceID(),
		workspaceLabel: st.WorkspaceLabel(), tab: n.traexTitle(id)}
	r.execution.Source = st.ModelSource()
	if r.cwd == "" {
		if t, ok := n.traexThread(id); ok && t.Cwd != "" {
			r.cwd = t.Cwd
		} else if p := codexhistory.RolloutPath(n.traexHome(), id); p != "" {
			r.cwd = codexhistory.MetaOf(n.traexHome(), p).Cwd
		}
	}
	return r
}

// resumeTabName names the tab a session is resumed in: its title (Claude's AI title, or the one it was given), so
// the tab reads as it did before it was closed rather than agent-<n>.
func (n *Node) resumeTabName(id string) string {
	_, _, title, _ := n.transcriptMeta(n.TranscriptPath(id))
	return title
}

// codexResume is what a Codex thread is resumed with: what its record says, as the caller corrected it.
type codexResume struct {
	launcher, cwd, mode, model, effort string
	visitor, readonly                  bool
	source                             modelhttp.Source
	task, workspace, workspaceLabel    string
	instructions                       string // the thread's own, when they had a channel
}

func codexResumeOf(st record.View) codexResume {
	return codexResume{launcher: st.Launcher(), cwd: st.Cwd(), mode: st.AppMode(), model: st.Model(), effort: st.ModelEffort(), visitor: st.Visitor(),
		readonly: st.DispatchReadonly(), source: st.ModelSource(), task: st.TaskID(), workspace: st.WorkspaceID(), workspaceLabel: st.WorkspaceLabel(),
		instructions: codexKeptTaskInstructions(st)}
}

// resumeOtherWith resumes a Codex or a compatible CLI that is not running, with text as its first message, the user's
// Resume (#4754): with the launcher, directory and model to resume with (st): the session's own, or
// what a Codex thread started outside Persona is resumed with (codexhandoff/resume.go). Herdr and Orca alike (#17044): a new
// terminal in the engine's workspace for its directory, or the shell its agent left.
func (n *Node) resumeOtherWith(ctx context.Context, id string, st codexResume, text string, images []proto.Image) error {
	ctx = n.WithResumeHost(ctx, id)
	if st.task != "" {
		ctx, _ = startflow.WithSpace(ctx, st.task, st.workspace, st.workspaceLabel)
	}
	if r := termflow.NewResume(n.hosts, &n.panes, n, n).EngineRefusal(ctx, id); r != nil {
		return r
	}
	launch, err := n.launcherFor(n.StartKind(ctx))
	if err != nil {
		return err
	}
	if fi, err := os.Stat(st.cwd); err != nil || !fi.IsDir() {
		return fmt.Errorf("directory %s does not exist", st.cwd)
	}
	if n.identityReader().Path(id) == "" {
		// A non-Codex family reaching here is TRAE: its private terminal resume is retired, and active TRAE runs on
		// the runtime/remote-driver extension. Historical threads remain readable through the read-only slice.
		return agentexec.UnsupportedAgentTypeError(traexAgent)
	}
	var argv []string
	var ok bool
	if st.launcher == "" {
		return sessionexec.Refusal(codexhandoff.ResumeRefused, "Cannot resume Codex thread safely: no verified Codex launcher is available.", nil)
	}
	if filepath.IsAbs(st.launcher) && codexdiscovery.IsCLIExecutable(st.launcher) {
		argv, ok = []string{st.launcher}, true
	} else {
		argv, ok = n.codexCommands().Launcher(ctx, st.launcher)
	}
	if !ok {
		return fmt.Errorf("启动器「%s」不再运行 Codex，没法接着这个会话", st.launcher)
	}
	// An ordinary session Persona started through a script it could not verify goes back through the same script, to the home it was made in.
	doubt, _ := n.codexCommands().WrapperDoubt(st.launcher, argv, false)
	if doubt != codexwrapper.CodexWrapperUnverified || !n.state.OwnsLaunch(id) || st.visitor || st.readonly || codexpolicy.ModeIsReadOnly(st.mode) || launchhook.Configured(os.Environ()) {
		if argv, err = n.handoff().SafeArgv(argv); err != nil {
			return err
		}
		if doubt, script := n.codexCommands().WrapperDoubt(st.launcher, argv, false); doubt != "" {
			return codexwrapper.CodexWrapperError(codexhandoff.ResumeRefused, codexwrapper.CodexWrapperResume, script, "")
		}
	}
	if st.visitor {
		st.mode = proto.ModePlan
	}
	if st.mode == "" && stockOrcaCodexArgv(st.launcher, argv) {
		// Orca's own Codex launch profile, as a new start of the stock launcher there runs it: the resumed Codex
		// gets the arguments it started with (codex_orca_launch_defaults.go). Herdr leaves the words as they are.
		if argv, err = codexOrcaLaunchDefaults(ctx, launch, argv); err != nil {
			return err
		}
	}
	if argv, err = n.reportLaunch().CodexArgs(st.launcher, argv, st.mode); err != nil {
		return err // Refuse conflicting permissions before creating a workspace, tab or attachment.
	}
	argv = codexTaskArgs(codexterminal.ExecutionArgs(argv, n.codexCommands().OwnEffort(ctx, argv, codexPaneEnv(launch), st.cwd, modelswitch.Execution{Model: st.model, Effort: st.effort})), st.instructions)
	if src, ok := n.codexPool.Source(id); ok {
		argv = codextakeover.HomeArgv(argv, src.Home(), canonicalCodexHome(n.codexHome(), n.home))
	}
	if err := (handoffCatalog{n}).Restore(ctx, id); err != nil {
		return err
	}
	paths, err := n.SaveImages(images)
	if err != nil {
		return err
	}
	if len(paths) > 0 {
		text = n.AttachSavedImages(text, paths, images)
	}
	ws, err := n.tabSpace(ctx, launch, st.cwd, "")
	if err != nil {
		return err
	}
	tab := n.resumeTabName(id)
	return sessionexec.Uncertain(n.resumeCodex(ctx, launch, id, st, argv, text, ws, tab))
}

// Resume already knows the thread and only waits for it to reappear in the host. A var for tests.
var codexResumeWait = 60 * time.Second

// resumeCodex runs `<launcher words> resume <id> -- <message>` (through codex-start, like a new Codex, in the thread's
// directory) in a new tab and waits until the engine shows that Codex in it. In a pane it was given (adoptedPane: a
// switch between engines, sessionexec/switchflow/move.go) it runs there once its shell is at rest.
func (n *Node) resumeCodex(ctx context.Context, launch host.Launcher, id string, st codexResume, argv []string, prompt, ws, tabName string) error {
	if st.visitor {
		if codexstart.OnRemote(argv) || n.codexCommands().ScriptRemote(st.launcher, argv) {
			return errors.New("cannot resume a visitor on a remote Codex server")
		}
		argv = codexstart.InsertBeforeDashDash(argv, agentexec.VisitorCodexArgs(n.bin, n.dir, id, false))
	}
	var reportToken string
	keepReports := false
	if !st.visitor && n.reportLaunch().UnavailableReason(runtime.GOOS, st.launcher, argv, st.mode, st.readonly) == "" {
		var err error
		reportToken, err = n.reports().Issue()
		if err != nil {
			return err
		}
		argv = codexstart.InsertBeforeDashDash(argv, readonlyreport.Args(n.bin))
		defer func() {
			if !keepReports {
				n.reportGrants.Make().Revoke(reportToken)
			}
		}()
	}
	if codexstart.OnRemote(argv) || n.codexCommands().ScriptRemote(st.launcher, argv) {
		argv = append(argv, "-C", st.cwd)
	}
	thread := id
	if _, raw, ok := n.CodexThread(id); ok && raw != "" {
		thread = raw
	}
	argv = append(argv, "resume", thread)
	prompt, filePrompt, deferPrompt := codexstart.PlanPromptDelivery(runtime.GOOS, argv, prompt, inertControls)
	dir, err := os.MkdirTemp(n.dir, "codex-start-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "start.json")
	// In an Orca terminal the resumed Codex keeps that terminal's hooks, as a new start there does (codex_start.go).
	owner, _ := launch.(interface{ Kind() string })
	isolateHooks := owner != nil && owner.Kind() == host.Orca
	b, _ := json.Marshal(codexstart.StartFile{Visitor: st.visitor, Source: sourceSession(st.source, id), SourceHosts: modelswitch.SourceHostsFor(st.source), Argv: argv, Prompt: filePrompt, Agent: classic.HerdrAgentFor(launch, "codex"), IsolateHooks: isolateHooks, Dir: st.cwd, ReadonlyReportToken: reportToken})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return err
	}
	ctx, err = n.prepareHerdrCoreProgram(ctx, launch, localInvocation(n.bin, shellQuote)+" codex-start "+localShellQuote(file), "")
	if err != nil {
		return err
	}
	defer termherdr.CleanupCoreStart(ctx)
	created, err := n.newTab(ctx, launch, st.cwd, ws, tabName, id)
	if err != nil {
		return err
	}
	pane := created.Pane.String()
	opening := n.panes.MarkStarting(pane) // keep the resumed reporting grant live until Codex is observed
	defer n.panes.EndStarting(opening)
	if err := n.settleShell(ctx, pane); err != nil {
		if adoptedPane(ctx) != nil {
			return err
		}
		return n.startTabFailed(ctx, launch, created, ws, id, err)
	}
	shells := n.startPaneShells(ctx, launch, created)
	typed, err := n.starter(ctx, launch).Type(ctx, created, ws, "", withToolEnvCommand(n.agentStartCommand(localInvocation(n.bin, shellQuote)+" codex-start "+localShellQuote(file), shellQuote, shells...), startflow.ToolEnv(ctx), localShellQuote, shells...), true, shells...) // typedstart.go
	if err != nil {
		if adoptedPane(ctx) != nil && filePrompt != "" && n.codexMessageMayHaveGone(ctx, pane, file) {
			return modelswitch.UnconfirmedStart(err) // a switch's message may be in it (sessionexec/switchflow/move.go)
		}
		return err // the tab is closed: no pane to bind
	}
	defer typed.Done()
	n.BindPaneSeen(pane, id, func() time.Time { return time.Time{} }) // the pane runs this thread (kept in its state): no guessing another rollout for it
	n.panes.BindGrant(readonlyreport.NewPaneGrants(&n.reportGrants), reportToken, pane, id, 0)
	if src, ok := n.codexPool.Source(id); ok && src.Home() != "" && n.codexPool != nil {
		n.codexPool.BindPane(pane, src.Home())
	}
	resumeWait := codexResumeWait
	if deferPrompt && codexterminal.StartWait > resumeWait {
		resumeWait = codexterminal.StartWait
	}
	wait, cancel := context.WithTimeout(ctx, resumeWait)
	defer cancel()
	for {
		if err := n.refreshHosts(wait); err == nil {
			if a, ok := n.agent(id); ok && a.PaneID == pane {
				// Codex may come up behind its own update offer, whose default is Update now: the next Enter (a
				// message, a /compact) would install it and quit Codex (#11316). Skipped as a new start skips it.
				n.settleCodexStartup(wait, pane)
				if deferPrompt {
					if err := codexstart.DeliverDeferredResume(wait, pane, prompt, resumeWait,
						func(c context.Context, p string, d time.Duration) error { return n.codexStarter().WaitBox(c, p, d) },
						n.composer().FirstInputPorts(wait, 0), n.composer().Submitted, adoptedPane(ctx) != nil, modelswitch.UnconfirmedStart); err != nil {
						return err
					}
				}
				n.state.ConfirmPaneRun(id, pane, n.boot.node)
				keepReports = true
				return nil
			}
		}
		if text, err := n.readPane(wait, pane, "visible", screen.DialogLines); err == nil {
			if codexstart.SignInScreen(text) {
				return codexstart.NotSignedIn()
			}
			if reason := startupErrorLine(text, "Error: Failed to resume session", "Failed to resume session"); reason != "" {
				return sessionexec.Refusal(codexhandoff.ResumeRefused, reason, nil)
			}
		}
		select {
		case <-wait.Done():
			paneText, _ := n.readPane(context.WithoutCancel(ctx), pane, "recent-unwrapped", 30)
			err := fmt.Errorf("Codex 没有在新标签页里接上会话 %s\n%s", id, lastLines(paneText, 12))
			if adoptedPane(ctx) != nil && filePrompt != "" && n.codexMessageMayHaveGone(ctx, pane, file) {
				return modelswitch.UnconfirmedStart(err) // a switch's message may be in it (sessionexec/switchflow/move.go)
			}
			return err
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (p handoffCatalog) Restore(ctx context.Context, id string) error {
	n := p.n
	home, thread, ok := n.CodexThread(id)
	if !ok {
		return nil
	}
	path := n.identityReader().Path(id)
	if path == "" || !codexArchived(home, path) {
		return nil
	}
	// Restore through Codex itself before its TUI or app-server resume can fail or block on an archived thread.
	restored, err := n.ArchiveCodex(ctx, id, home, thread, false)
	if err != nil {
		return err
	}
	if restored.Native != startflow.NativeArchiveDone {
		return sessionexec.Refusal(startflow.NativeArchiveFailed, "Codex cannot restore its archived session: "+restored.Reason, nil)
	}
	return nil
}

// newTab opens a tab in workspace ws for cwd, named tabName (or agent-<n>); with no workspace, a new one named after
// the directory, whose first tab it is. Its shell starts with startShellEnvFor("") where the engine takes one (terminal_launch_env.go).
// The pane is marked as Persona's (reclaim.TabToken, the session id when it is already known): once its agent exits,
// the tab stays with the shell, linked to the session (personatab.go).
func (n *Node) newTab(ctx context.Context, launch host.Launcher, cwd, ws, tabName, id string) (*host.Created, error) {
	ts := taskSpaceIn(ctx, launch)
	if c := adoptedPane(ctx); c != nil { // "Run Agent Here": the pane the user picked, not a new tab (panes_actions.go)
		ts.Adopt()
		if a, ok := launch.(paneAdopter); ok {
			if err := a.AdoptPane(ctx, c.Pane, cwd); err != nil {
				return nil, err
			}
		}
		return c, nil
	}
	if c, err := startflow.ClaimOf(ctx).Tab(ctx); err != nil || c != nil { // a failed start's kept tab (startremedy.go)
		ts.Adopt()
		if err == nil {
			n.reclaimer().MarkTab(ctx, launch, c.Pane, id)
		}
		return c, err
	}
	var created *host.Created
	var err error
	if ws == "" {
		label := filepath.Base(cwd)
		if ts != nil {
			label = ts.Label()
		}
		if created, err = createStartSpaceWithDir(ctx, launch, n.dir, cwd, label); err == nil && created.SlotID != "" {
			var taken map[string]bool
			if _, ok := launch.(*termherdr.CoreHost); ok {
				taken = n.tabLabels(ctx, launch, created.SpaceID) // CreateSpace can reuse an app space by its folder.
			}
			_ = renameSlot(ctx, launch, created.SlotID, scan.TabLabel(tabName, taken))
		}
		// Orca opens the tab in the worktree that holds cwd: one Orca just made for this Agent (worktree.add) has a first
		// shell that is Persona's, gone now as after a start into the workspace by id (#17050).
		if _, orca := launch.(*orcaHost); orca && err == nil && created.SpaceID != "" {
			n.reclaimer().CloseWorktreeShells(ctx, launch, created.SpaceID, created.Pane.String())
		}
	} else {
		created, err = createStartSlotWithDir(ctx, launch, n.dir, ws, cwd, scan.TabLabel(tabName, n.tabLabels(ctx, launch, ws)))
		var missing *herdr.Error
		if h, ok := launch.(*herdrHost); ok && startflow.Reopen(ctx) &&
			errors.As(err, &missing) && missing.Code == "workspace_not_found" {
			created, err = n.reopenWorktreeTab(ctx, h, ws, cwd, tabName)
		}
		if err == nil {
			if ts != nil && created != nil && created.SpaceID == "" {
				created.SpaceID = ws
			}
			n.reclaimer().CloseWorktreeShells(ctx, launch, cmp.Or(created.SpaceID, ws), created.Pane.String()) // the Agent's tab is the worktree's tab now
		}
	}
	if err != nil {
		return nil, scan.HostFailure(ctx, "terminal_open_failed", err)
	}
	n.bindings().Forget(created.Pane.String()) // a new tab: whatever ran in a pane of its id before, nothing runs in it yet
	ts.Opened(created.SpaceID)
	n.reclaimer().MarkTab(ctx, launch, created.Pane, id)
	markTaskTerminal(ctx, launch, created.Pane)
	if h, ok := launch.(*orcaHost); ok {
		h.markOrcaTerminal(ctx, created.Pane, id)
	}
	return created, nil
}

// paneAdopter is a launcher that types a start only into a terminal it opened itself unless told it may (Orca's
// single-use launch grant, orcaHost.Run): newTab grants it the pane a start was told to use, which the host checks
// again right before it types.
type paneAdopter interface {
	AdoptPane(ctx context.Context, pane host.PaneRef, cwd string) error
}
