package node

import (
	"context"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startreceipt"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) terminalGoal() codexterminal.Goals {
	return codexterminal.Goals{
		Composer: n.composer(),
		Identity: n.identityReader(),
		Exec:     n.execution(),
		Parent:   n.firstPromptParent,
		Tasks:    &n.firstWait,
		Poll:     termflow.GoalVerdictPoll,
		Facts:    goalFacts{streamSite{n: n}},
		Ops:      terminalPaneHost{n},
	}
}

type goalFacts struct{ streamSite }

func (p goalFacts) Check(ctx context.Context, pane string) error {
	return p.n.terminalInput().Check(ctx, pane, p.n.cli("codex"), inputwire.SendOptions{})
}

func (p goalFacts) RecordedGoal(path string) *proto.GoalInfo {
	_, _, g, _ := p.n.metadata().BackgroundTasks(path)
	return g
}

func (n *Node) startCleanup() codexterminal.Cleanup {
	return codexterminal.Cleanup{
		WaitDriver: n.waitDriver(),
		Identity:   n.identityReader(),
		Queue:      &n.failedStarts,
		Reports:    n.reportGrants.Make(), PaneGrants: readonlyreport.NewPaneGrants(&n.reportGrants),
		Site: cleanupSite{n},
	}
}

type cleanupSite struct{ n *Node }

func (p cleanupSite) Orca(l host.Launcher) bool               { _, ok := l.(*orcaHost); return ok }
func (p cleanupSite) Adopted(ctx context.Context) bool        { return adoptedPane(ctx) != nil }
func (p cleanupSite) Thread(id string) (string, string, bool) { return p.n.CodexThread(id) }
func (p cleanupSite) CloseBackend(ctx context.Context, l host.Launcher, c *host.Created, ws string) bool {
	return p.n.closeRejectedBackendTab(ctx, l, c, ws)
}

func (p cleanupSite) Archive(ctx context.Context, id string) (bool, error) {
	_, err := p.n.archives().Native(ctx, id, true)
	return runtimeextras.RPCCode(err) == startflow.NativeArchiveBusy, err
}

func (p cleanupSite) Gone(ctx context.Context, launch host.Launcher, created *host.Created) bool {
	h, ok := launch.(*herdrHost)
	if !ok {
		return false
	}
	target, err := h.Target(ctx, created.Pane.ID)
	if err != nil {
		return false
	}
	// Host.Snapshot can substitute a cached named-session layout; only query this pane's actual server.
	layout, err := classic.LayoutOf(ctx, target.Client(), target.SessionName())
	if err != nil || layout == nil {
		return false
	}
	return codexstart.PaneGone(layout.Panes, layout.Agents, created.Pane.String())
}

func (m modelExecution) TerminalLaunch() (modelswitch.Execution, recordwire.TerminalExecution) {
	return m.Execution, m.terminal()
}

func (n *Node) codexStarter() codexterminal.Starter {
	return codexterminal.Starter{
		Cleanup:          n.startCleanup(),
		Commands:         n.codexCommands(),
		Dir:              n.dir,
		Poll:             n.readinessPoll(),
		Grants:           n,
		VisitorMismatch:  nodekit.ErrVisitorMismatch,
		UnknownOutcome:   startreceipt.UnknownOutcome(),
		ReportArgs:       readonlyreport.Args(n.bin),
		ReportsSupported: readonlyreport.SupportedPlatform(runtime.GOOS),
		Records:          startRecords{n},
		Terminal:         startTerminal{n: n},
		Review:           reviewSite{terminalPaneHost{n}},
		Shell:            startShell{n},
	}
}

type startRecords struct{ n *Node }

func (p startRecords) WaitContext(ctx context.Context) codexterminal.WaitContext {
	id, restored := ctx.Value(clearRestoreWaitKey{}).(string)
	w := codexterminal.WaitContext{ID: id, Restored: restored, Cleared: startflow.ClearedBy(ctx), Retry: startflow.RetryStartFrom(ctx)}
	if clear := startflow.ClearingSession(ctx); clear != nil {
		w.Excluded = clear.ID()
	}
	return w
}

func (p startRecords) Clearing(ctx context.Context) bool {
	return startflow.ClearingSession(ctx) != nil
}
func (p startRecords) Bind(pane, id string)   { p.n.BindPaneSeen(pane, id, time.Now) }
func (p startRecords) Alias(id string) string { return p.n.ResolveAlias(id) }
func (p startRecords) Place(ctx context.Context, l host.Launcher, pane, id string) record.StartPlace {
	return startPlaceOf(ctx, l, pane, id)
}

func (p startRecords) Controls(s *proto.Session, id string) { p.n.codexPaneControls(s, p.n.metaOf(id)) }
func (p startRecords) Import(ctx context.Context, prompt, id string, thread *codexdaemon.PreparedThread) (string, error) {
	return deliverCompactHandoff(ctx, prompt, id, thread.InjectHandoff)
}

type startTerminal struct {
	n *Node
	LocalCLI
}

func (p startTerminal) Environment(l host.Launcher) []string { return codexPaneEnv(l) }
func (p startTerminal) Agent(l host.Launcher) string         { return classic.HerdrAgentFor(l, "codex") }
func (p startTerminal) BackendCwd(ctx context.Context, a host.Agent) string {
	return p.n.backendAgentCwd(ctx, a, true)
}

func (p startTerminal) MayHaveSent(ctx context.Context, pane, file string) bool {
	return p.n.codexMessageMayHaveGone(ctx, pane, file)
}

func (p startTerminal) Exit(pane, file string) func(context.Context, string) error {
	var exit []*paneStartExit
	if file != "" {
		exit = []*paneStartExit{{file: file}}
	}
	return func(ctx context.Context, text string) error { return p.n.codexStartupFailure(ctx, pane, text, exit) }
}

type startShell struct{ n *Node }

func (p startShell) Prepare(ctx context.Context, l host.Launcher, command, id string) (context.Context, error) {
	return p.n.prepareHerdrCoreProgram(ctx, l, command, id)
}

func (p startShell) Cleanup(ctx context.Context) { termherdr.CleanupCoreStart(ctx) }
func (p startShell) Create(ctx context.Context, l host.Launcher, cwd, ws, tab string) (*host.Created, error) {
	return p.n.newTab(ctx, l, cwd, ws, tab, "")
}

func (p startShell) Settle(ctx context.Context, pane string) error { return p.n.settleShell(ctx, pane) }
func (p startShell) Failed(ctx context.Context, l host.Launcher, c *host.Created, ws, id string, err error) error {
	return p.n.startTabFailed(ctx, l, c, ws, id, err)
}

func (p startShell) Type(ctx context.Context, l host.Launcher, c *host.Created, ws, anchor, cmd string) (codexterminal.Typed, error) {
	shells := p.n.startPaneShells(ctx, l, c)
	line := p.n.agentStartCommand(cmd, shellQuote, shells...)
	typed, err := p.n.starter(ctx, l).Type(ctx, c, ws, anchor, withToolEnvCommand(line, startflow.ToolEnv(ctx), localShellQuote, shells...), true, shells...)
	return typedCommand{p.n, typed}, err
}

type typedCommand struct {
	n       *Node
	command *termflow.Typed
}

func (p typedCommand) Done() { p.command.Done() }
func (p typedCommand) Preserve(pane, ws, cwd, launcher string, err error, screen string) {
	name, content := p.command.PreserveScript()
	startflow.NewEvidence(p.n.dir).Save(inputwire.StartEvidence{Engine: "Codex", Pane: pane, Workspace: ws, Cwd: cwd, Launcher: launcher, Code: runtimeextras.RPCCode(err), Error: inputwire.StartErrorText(err.Error())}, name, content, screen)
}

type reviewSite struct{ terminalPaneHost }

func (p reviewSite) MatchesThread(id, thread string) bool {
	return p.n.agentCallers().CodexSessionMatchesThread(id, thread)
}

func (p reviewSite) Connected() bool { return p.n.reviewSeat().connected() }
func (p reviewSite) Owner(ctx context.Context) codexterminal.ReviewOwner {
	ref := startflow.HandoverFrom(ctx)
	if ref == nil {
		return nil
	}
	return &reviewStart{ref: ref, opening: reviewSeat{p.n}}
}

type reviewStart struct {
	ref           *startflow.Handover
	opening, next reviewSeat
}

func (p *reviewStart) Live() bool { return p.opening.n.processes.Resident() != nil }
func (p *reviewStart) Moved() bool {
	p.next = p.opening.n.reviewSeat()
	return p.next.connected() && p.next != p.opening
}

func (p *reviewStart) Take(pane, id string, claimed bool) (codexterminal.Starter, error) {
	next, err := p.next.takeStart(p.ref, pane, id, claimed)
	if err != nil {
		return codexterminal.Starter{}, err
	}
	return next.codexStarter(), nil
}

func (*Node) ReportChannel(token string) codexdaemon.Report { return readonlyreport.NewChannel(token) }
func (n *Node) UnavailableReason(goos, launcher string, argv []string, mode string, enforced bool) string {
	return n.reportLaunch().UnavailableReason(goos, launcher, argv, mode, enforced)
}
func (n *Node) Issue() (string, error) { return n.reports().Issue() }

func (*Node) RecordChannel(ctx context.Context, verified bool) {
	readonlyreport.RecordStartChannel(ctx, verified)
}
