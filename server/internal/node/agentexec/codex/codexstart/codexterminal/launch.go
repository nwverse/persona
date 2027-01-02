package codexterminal

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Fresh terminal starts wait for the composer or for the first message to appear in the thread:
// PERSONA_CODEX_START_WAIT, a positive Go duration such as "90s" or "4m" on the node.
var StartWait = codexstart.WaitFromEnv(log.Printf)

// Launch owns the original command, pane and prepared thread until the
// first turn is confirmed. A switch retains ownership of its adopted pane.
func (n Starter) Launch(ctx context.Context, launch host.Launcher, cwd, launcher string, argv []string, spec LaunchSpec, prompt, ws, tabName, mode string) (*proto.Session, error) {
	execution, terminal := spec.TerminalLaunch()
	startedAt, remote, hookName := time.Now(), codexstart.OnRemote(argv), n.Terminal.HookVar(os.Environ())
	hookActive := hookName != ""
	doubt, script := n.WrapperDoubt(launcher, argv, false)
	if runtime.GOOS == "windows" && codex.ModeIsReadOnly(mode) && (remote || doubt != "") {
		return nil, fmt.Errorf("%s", i18n.T(i18n.From(ctx), "node-codex-start.readonly_remote"))
	}
	if hookActive && remote {
		return nil, fmt.Errorf("codex --remote connects to an external app-server and cannot run while %s is active", hookName)
	}
	if err := codexwrapper.CodexWrapperStartRefusal(doubt, script, hookActive, codex.ModeIsReadOnly(mode) || execution.EnforceReadonly || execution.Visitor); err != nil {
		return nil, err
	}
	if execution.Source.Role == "" {
		execution.Source.Role = "task_agent"
	}
	execution.Source.Session = "" // a fresh Codex thread has no Persona session ID yet
	if execution.Model == "" && !remote && !codexstart.HasModelOrProfile(argv, codexstart.ValueFlags) {
		if codexHome, ok := codexstart.ConfigHomeForArgv(argv, n.UserHome, n.Commands.Home); ok {
			if err := ValidateConfigModel(codexHome); err != nil {
				return nil, err
			}
		}
	}
	waiting := strings.TrimSpace(prompt) == ""
	if execution.Visitor {
		given := sessionassistant.NewIDFrom(ctx)
		if given == "" || waiting || codexstart.OnRemote(argv) || !codex.ModeIsReadOnly(mode) || n.State == nil {
			return nil, n.VisitorMismatch
		}
		argv = codexstart.InsertBeforeDashDash(argv, agentexec.VisitorCodexArgs(n.Bin, n.Dir, given, false))
		// Discovery matches the first message. Distinguish even a simultaneous
		// owner start in the same directory with identical user text.
		prompt = "[Visitor task " + randHex(12) + "]\n" + prompt
	}
	if waiting {
		prompt = ""
	}
	if mode == "bypassPermissions" {
		argv = n.BypassArgv(launcher, argv)
	}
	if err := n.CheckWritable(ctx, n.Terminal.Environment(launch), launcher, argv, cwd); err != nil {
		return nil, err
	}
	key := cwd + "\x00" + launcher
	if execution.Visitor {
		key += "\x00visitor"
	}
	if err := n.Retry(ctx, key); err != nil {
		return nil, err
	}
	runs := n.OwnEffort(ctx, argv, n.Terminal.Environment(launch), cwd, execution)
	readOnly := codex.ModeIsReadOnly(mode) || execution.EnforceReadonly
	reason := n.Grants.UnavailableReason(runtime.GOOS, launcher, argv, mode, execution.EnforceReadonly)
	if reason != "" && readOnly {
		n.IO.Logf("codex %s: local read-only reporting channel unavailable: %s", launcher, reason)
	}
	localReports := !execution.Visitor && reason == ""
	keep := false
	reportKeep := false
	var reportToken string
	if localReports {
		var err error
		if reportToken, err = n.Grants.Issue(); err != nil {
			return nil, err
		}
		defer func() {
			if !reportKeep {
				n.Reports.Revoke(reportToken)
			}
		}()
	}
	var prepared *codexdaemon.PreparedThread
	// Read-only Windows tools authenticate against the local Codex process.
	// A prepared shared thread would put its tool descendants under a daemon.
	// When an external launch-exec hook is active, skip prepared shared threads for the same reason.
	dedicatedInstructions := execution.TaskInstructions != "" && slices.Contains(argv, TaskConfig(execution.TaskInstructions))
	// A visitor must start with its own process configuration, never a
	// thread prepared on the shared daemon.
	if execution.Visitor || execution.CodexEffortFallback == proto.CodexFallbackAnnounced {
		runs.Effort = execution.Effort
	} else if !hookActive && !(runtime.GOOS == "windows" && readOnly && !remote) && (n.Records.Clearing(ctx) || execution.CompactHandoffID != "" || codexdaemon.ShouldPrepareThread(argv, cwd, runs, dedicatedInstructions)) {
		var err error
		var report codexdaemon.Report
		if reportToken != "" {
			report = n.Grants.ReportChannel(reportToken)
		}
		prepared, err = n.Pool.PrepareEffort(ctx, launch, argv, cwd, execution, report, n.CLI, n.Terminal.Environment(launch))
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			if prepared != nil {
				prepared.Discard()
			}
			return nil, err
		}
		if prepared == nil && runs.Effort != "" && execution.CodexEffortFallback == proto.CodexFallbackNotify && !remote {
			return nil, sessionexec.Refusal(proto.CodeCodexEffortTerminal, i18n.T(i18n.From(ctx), "assistant-tasks.codex_effort_terminal"), nil)
		}
	}
	if runtime.GOOS == "windows" {
		prompt = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(n.Text.Inert(prompt))
	}
	filePrompt := prompt
	anchor := ""
	if prepared != nil {
		anchor = prepared.Public()
		defer func() {
			if !keep && prepared != nil {
				prepared.Discard()
			}
		}()
		if execution.CompactHandoffID != "" {
			var err error
			prompt, err = n.Records.Import(ctx, prompt, execution.CompactHandoffID, prepared)
			if err != nil {
				n.IO.Logf("could not confirm compact handoff import: %v", err)
				return nil, n.UnknownOutcome
			}
		}
		argv = prepared.AttachArgs(argv)
		filePrompt = ""
	} else {
		if localReports {
			runs.Effort = execution.Effort
		}
		argv = ExecutionArgs(argv, runs)
		if localReports {
			argv = codexstart.InsertBeforeDashDash(argv, n.ReportArgs)
		}
		if codexdaemon.UsesSharedDaemon(argv, n.Bin) && !hookActive {
			home, _ := codexstart.ConfigHomeForArgv(argv, n.UserHome, n.Commands.Home)
			if err := n.Pool.HealDaemonSocket(ctx, cmp.Or(home, n.Commands.Home)); err != nil {
				return nil, err // a new tab would only show Codex failing to connect after the startup wait
			}
		}
		if remote {
			// A launcher on an explicit app-server (--remote) sends no directory unless told one.
			argv = append(argv, "-C", cwd)
		}
	}
	deferPrompt := false
	if prepared == nil && !waiting {
		prompt, filePrompt, deferPrompt = codexstart.PlanPromptDelivery(runtime.GOOS, argv, prompt, n.Text.Inert)
	}
	// A prepared thread carries the token in its thread/start MCP config, not the TUI environment.
	fileReportToken := reportToken
	if prepared != nil {
		fileReportToken = ""
	}
	dir, err := os.MkdirTemp(n.Dir, "codex-start-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) // codex-start removes the file once read; the directory goes when the start ends
	file := filepath.Join(dir, "start.json")
	owner, _ := launch.(interface{ Kind() string })
	isolateHooks := owner != nil && owner.Kind() == host.Orca
	b, _ := json.Marshal(codexstart.StartFile{Visitor: execution.Visitor, Source: execution.Source, SourceHosts: modelswitch.SourceHostsFor(execution.Source), Argv: argv, Prompt: filePrompt, Agent: n.Terminal.Agent(launch), IsolateHooks: isolateHooks, Dir: cwd, ReadonlyReportToken: fileReportToken})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return nil, err
	}
	ctx, err = n.Shell.Prepare(ctx, launch, hostproc.LocalInvocation(n.Bin, osproc.ShellQuote)+" codex-start "+hostproc.LocalShellQuote(file), "")
	if err != nil {
		return nil, err
	}
	defer n.Shell.Cleanup(ctx)
	created, err := n.Shell.Create(ctx, launch, cwd, ws, tabName) // retire.go
	if err != nil {
		return nil, err
	}
	pane := created.Pane.String()
	opening := n.Panes.MarkStarting(pane) // no guessing a thread for it meanwhile (setAgentsAt)
	defer n.Panes.EndStarting(opening)    // of the node that opened it: a review may hand the start to its successor
	began := time.Now()
	if err := n.Shell.Settle(ctx, pane); err != nil { // the fresh shell at rest first (shellsettle.go, #2570)
		return nil, n.Shell.Failed(ctx, launch, created, ws, anchor, err)
	}
	typed, err := n.Shell.Type(ctx, launch, created, ws, anchor, hostproc.LocalInvocation(n.Bin, osproc.ShellQuote)+" codex-start "+hostproc.LocalShellQuote(file))
	if err != nil {
		if n.Site.Adopted(ctx) && filePrompt != "" && n.Terminal.MayHaveSent(ctx, pane, file) {
			return nil, modelswitch.UnconfirmedStart(err) // a switch's message may be in it (sessionexec/switchflow/move.go)
		}
		return nil, err
	}
	defer typed.Done()
	exited := n.opening(pane, file)
	var id string
	if prepared != nil || waiting || deferPrompt {
		err = exited.Wait(StartPoll, StartWait).Box(ctx, n.Site.Adopted(ctx))
		if prepared != nil {
			id = prepared.Raw()
		} else if waiting && errors.Is(err, codexstart.ErrBoxLate) && !n.Records.Clearing(ctx) {
			// Codex runs but its box has not come up yet: the row all the same, and its tab stays. Nothing is queued in it
			// that could run later; the first message waits for the box itself (codexBoxFor).
			n.IO.Logf("codex %s: its input box did not come within %s; offering the row anyway", pane, StartWait)
			err = nil
		}
	} else {
		id, err = exited.Wait(n.Poll, StartWait).Thread(ctx, cwd, prompt, began)
	}
	var review *codexstart.Review
	if errors.As(err, &review) && n.Peer != nil && !n.Site.Adopted(ctx) && !execution.Visitor && !n.Records.Clearing(ctx) {
		h, _, hostErr := n.Review.PaneHost(pane)
		if hostErr != nil {
			keep = true
			return nil, n.UnknownOutcome
		}
		owner := n.Review.Owner(ctx)
		caller := sessionexec.StartCallerFrom(ctx)
		reviewCtx, cancel := codexstart.ReviewContext(ctx, n.Peer, owner != nil && owner.Live(), caller.ReplyBy())
		defer cancel()
		p := codexstart.ReviewPorts{Host: h, Created: created, Session: anchor, RawThread: id, CardID: randHex(16), Wait: n.opening(pane, "").Wait(StartPoll, StartWait),
			Ask: n.Review.Ask, Connected: n.Review.Connected, Todo: caller.Todo(),
			Owners: func() map[string]string { return n.Holders().Owner }, MatchesThread: n.Review.MatchesThread}
		id, err = review.Wait(reviewCtx, p, cwd, filePrompt, began)
		if err != nil && reviewCtx.Err() != nil {
			// The review's own deadline ended it: the screen, the cleanup and the reply still need their reserve, or
			// a failed tab close would drop the hooks_review reason from the refusal (StartFailure).
			var stop context.CancelFunc
			ctx, stop = context.WithTimeout(context.WithoutCancel(ctx), codexstart.ReviewReplyReserve)
			defer stop()
		} else {
			ctx = reviewCtx
		}
		if err != nil && review.Uncertain(filePrompt != "") {
			keep = true
			return nil, failure(proto.CodeStartOutcomeUnknown, i18n.T(i18n.From(ctx), "node-codex-start.review_unknown"), map[string]string{"delivered": sessionexec.DeliveredUnknown})
		}
		if err == nil {
			startedAt = time.Now()
			if owner != nil && owner.Moved() {
				claimed := prepared == nil && id != ""
				if claimed {
					defer n.Panes.Unclaim(id)
				}
				next, err := owner.Take(pane, id, claimed)
				if err != nil {
					return nil, err
				}
				n = next
			}
		}
	}
	var promptSent bool
	if err == nil && deferPrompt {
		id, promptSent, err = codexstart.DeliverDeferredStart(ctx, pane, cwd, prompt, startedAt, began, n.Composer.FirstInputPorts(ctx, 0),
			exited.Wait(n.Poll, StartWait))
	}
	if err != nil {
		shown := codexstart.FailureScreen(ctx, pane, HooksReviewRefusal(err), n.IO.ReadPane)
		// Preserve the self-deleting start script and the pane at the failure before cleanup can close it (#21297).
		typed.Preserve(pane, ws, cwd, launcher, err, shown)
		if n.Site.Adopted(ctx) && (filePrompt != "" && n.Terminal.MayHaveSent(ctx, pane, file) || promptSent) {
			// A switch's message (sessionexec/switchflow/move.go) may be in the Codex the line started: no other start may get it too.
			return nil, modelswitch.UnconfirmedStart(fmt.Errorf("%v\n%s", err, osproc.LastLines(shown, 12)))
		}
		var cleanupErr error
		// A pane it did not open (a switch from Claude Code, sessionexec/switchflow/move.go) is the user's terminal and is never
		// closed: the switch quits what the start left in it (switchflow.Terminal.Clear).
		if !n.Site.Adopted(ctx) {
			start := FailedStart{Launch: launch, Created: created, Workspace: ws}
			if prepared == nil {
				identify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				start.Session = n.FailedSession(identify, pane, began)
				cancel()
			}
			if cleanupErr = n.Drop(ctx, key, start, prepared); cleanupErr == nil {
				prepared = nil
			}
		}
		if prepared != nil {
			prepared.KeepRollout() // the pane may still be using it
		}
		return nil, codexstart.StartFailure(err, cleanupErr, osproc.LastLines(shown, 12))
	}
	if waiting && prepared == nil {
		s := n.OpenWait(ctx, pane, cwd, launcher, mode, spec, began, reportToken)
		keep, reportKeep = true, true
		if readOnly && !execution.Visitor && n.ReportsSupported {
			n.Grants.RecordChannel(ctx, reportToken != "" && n.Reports.Verified(reportToken))
		}
		return s, nil
	}
	if prepared != nil {
		id = prepared.Public()
	} else {
		defer n.Panes.Unclaim(id)
	}
	if execution.Visitor && !n.State.ReserveVisitor(id, recordwire.VisitorStart{Launcher: launcher, Cwd: cwd}) {
		return nil, n.Shell.Failed(ctx, launch, created, ws, "", n.VisitorMismatch)
	}
	n.Records.Bind(pane, id)
	n.Binding.NameTab(ctx, pane, id) // the tab was marked before the thread was known (personatab.go)
	n.State.StartCodex(id, n.Records.Alias, n.Records.Place(ctx, launch, pane, id), launcher, cwd, terminal, execution.Source, StartFacts(mode, execution, began, dedicatedInstructions))
	n.Panes.BindGrant(n.PaneGrants, reportToken, pane, id, 0)
	reportKeep = reportToken != "" && prepared == nil
	_ = n.Rows.Refresh(ctx)
	n.Pool.JoinPanes(ctx, n.Pool.ObserveExits(n.Identity.Tracker))
	if prepared != nil {
		keep = true
		// This route can still withhold the first message if the terminal is in
		// the wrong directory. Creation itself already produced a native thread.
		if b := localws.LaunchFrom(ctx); b != nil && host.ParsePane(pane).Kind == host.Orca {
			a := n.StartAgent(ctx, id, pane, cwd, proto.StatusWorking)
			if n.Terminal.BackendCwd(ctx, a) != b.Root() {
				if err := b.RecordLaunchSession(id); err != nil {
					return nil, err
				}
				return nil, b.CwdMismatch()
			}
		}
		if prompt != "" {
			if review != nil {
				if !prepared.ReadyForReview(n.Pool) || !review.Ready(ctx) {
					return nil, n.UnknownOutcome
				}
			}
			if err := prepared.SendFirst(ctx, prompt, startedAt); err != nil {
				return nil, n.FirstFailed(ctx, key, FailedStart{Launch: launch, Created: created, Workspace: ws, Session: prepared.Public(), Thread: prepared}, prepared, err)
			}
		}
		// Commit the grant only after every prepared-start check and first send succeeds; failures revoke.
		reportKeep = reportToken != ""
		if reportKeep {
			n.Reports.MarkVerified(reportToken)
		}
	}
	if readOnly && !execution.Visitor && n.ReportsSupported {
		n.Grants.RecordChannel(ctx, reportKeep && (prepared != nil || n.Reports.Verified(reportToken)))
	}
	a := n.StartAgent(ctx, id, pane, cwd, proto.StatusWorking)
	s := n.Rows.SessionRow(id, a)
	s.Agent = "codex"
	if host.ParsePane(pane).Kind != host.Botmux {
		s.CodexRoute, s.CodexRouteNote = n.Pool.Route(id, n.State, n.Discovery.Argv)
		n.Records.Controls(s, id)
	}
	return s, nil
}

func (n Starter) StartAgent(ctx context.Context, id, pane, cwd, status string) host.Agent {
	backendOrca := localws.LaunchFrom(ctx) != nil && host.ParsePane(pane).Kind == host.Orca
	if a, ok := n.Rows.Agent(id); ok && (!backendOrca || a.PaneID == pane) {
		return a
	}
	if backendOrca {
		if a, err := n.Rows.PaneAgent(ctx, pane); err == nil && a != nil && a.Agent == "codex" {
			return *a
		}
		cwd = "" // A requested directory cannot verify an unobserved backend launch.
	}
	return host.Agent{Agent: "codex", PaneID: pane, Cwd: cwd, AgentStatus: status}
}

// HooksReviewRefusal distinguishes a pending hook review from other startup failures.
func HooksReviewRefusal(err error) bool {
	var coded *rpc.Error
	return errors.As(err, &coded) && coded.Code == proto.CodeAgentStartStalled && reviewReason(coded.Data)
}

// OpenWait makes the waiting row of a Codex the start opened with no message and answers with it.
func (n Starter) OpenWait(ctx context.Context, pane, cwd, launcher, mode string, spec LaunchSpec, began time.Time, reportToken string) *proto.Session {
	execution, terminal := spec.TerminalLaunch()
	facts := n.Records.WaitContext(ctx)
	id, excluded := facts.ID, facts.Excluded
	if !facts.Restored {
		id = codexask.WaitID()
	}
	w := panes.NewWait(id, pane, cwd, began, false, excluded)
	at := recordwire.StartHost{Pane: pane, Backend: localws.LaunchFrom(ctx) != nil && host.ParsePane(pane).Kind == host.Orca}
	n.State.StartCodexWait(id, record.NewStartPlace(at, facts.Cleared, facts.Retry), launcher, cwd, terminal, StartFacts(mode, execution, began, false))
	// The hub gives the binding back after a restart, which is how the row is known again (codexWaitOf).
	previous := n.Panes.AddWait(n.PaneGrants, w, reportToken)
	n.Start()
	if previous != nil && previous.Manual() {
		n.State.DetachPane(previous.ID()) // an explicit start took a pane discovered while its tab was opening
	}
	n.IO.Logf("codex %s: open with no first message, row %s", pane, id)
	_ = n.Rows.Refresh(ctx)
	if excluded != "" {
		// Some Codex versions already report the new native thread. A lazy thread stays on its empty waiting row.
		if thread, how := n.Choose(w, n.Holders()); thread != "" {
			n.Attach(ctx, w, thread, how)
		}
		if thread := n.Panes.View().Attached(id); thread != "" {
			return n.Rows.SessionRow(thread, n.StartAgent(ctx, thread, pane, cwd, proto.StatusIdle))
		}
	}
	a := n.StartAgent(ctx, id, pane, cwd, proto.StatusIdle)
	s := n.Rows.SessionRow(id, a)
	codexask.WaitRow(s, a)
	s.UpdatedAt = began.UTC()
	return s
}

// randHex returns n random bytes encoded as lowercase hex.
func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// failure is a coded failure of something other than a message (a tab, a pane, a start's new tab): code and data for
// the hub to word in the reader's language (apierr), message the default language's words. Unlike refusal it says
// nothing about delivery.
func failure(code, message string, data map[string]string) error {
	e := &rpc.Error{Code: code, Message: message}
	if len(data) > 0 {
		e.Data, _ = json.Marshal(data)
	}
	return e
}

func reviewReason(data []byte) bool {
	var v struct{ Reason string }
	return json.Unmarshal(data, &v) == nil && v.Reason == proto.StartReasonHooksReview
}

type LaunchSpec interface {
	TerminalLaunch() (modelswitch.Execution, recordwire.TerminalExecution)
}

type Shell interface {
	Prepare(context.Context, host.Launcher, string, string) (context.Context, error)
	Cleanup(context.Context)
	Create(context.Context, host.Launcher, string, string, string) (*host.Created, error)
	Settle(context.Context, string) error
	Failed(context.Context, host.Launcher, *host.Created, string, string, error) error
	Type(context.Context, host.Launcher, *host.Created, string, string, string) (Typed, error)
}

type Typed interface {
	Done()
	Preserve(string, string, string, string, error, string)
}

type startupPane struct {
	WaitDriver
	pane string
	exit func(context.Context, string) error
}

func (t startupPane) Wait(poll, limit time.Duration) codexstart.Wait {
	return codexstart.NewWait(t, poll, limit, codexdialog.DialogPause)
}

func (t startupPane) Read(ctx context.Context) (string, error) {
	return t.IO.ReadPane(ctx, t.pane, "visible", screen.DialogLines)
}

func (t startupPane) SendKeys(ctx context.Context, keys ...string) error {
	return t.IO.SendKeys(ctx, t.pane, keys...)
}

func (t startupPane) Failure(ctx context.Context, text string) error {
	if t.exit != nil {
		return t.exit(ctx, text)
	}
	return nil
}

func (t startupPane) RunsCodex(ctx context.Context) bool {
	agent, err := t.Rows.PaneAgent(ctx, t.pane)
	return err == nil && agent != nil && agent.Agent == "codex"
}

func (t startupPane) Threads() iter.Seq[codexask.LazyThread] { return t.Files.RecentThreads(t.pane) }
func (t startupPane) Claim(thread string) bool               { return t.Panes.Claim(t.pane, thread) }
func (n Starter) opening(pane, file string) startupPane {
	return startupPane{n.WaitDriver, pane, n.Terminal.Exit(pane, file)}
}

func (n Starter) WaitBox(ctx context.Context, pane string, limit time.Duration) error {
	return n.opening(pane, "").Wait(StartPoll, limit).Box(ctx, n.Site.Adopted(ctx))
}

type StartTerminal interface {
	HookVar([]string) string
	Environment(host.Launcher) []string
	Agent(host.Launcher) string
	BackendCwd(context.Context, host.Agent) string
	MayHaveSent(context.Context, string, string) bool
	Exit(string, string) func(context.Context, string) error
}

type ReviewOwner interface {
	Live() bool
	Moved() bool
	Take(string, string, bool) (Starter, error)
}

type ReviewSite interface {
	MatchesThread(string, string) bool
	PaneHost(string) (host.Host, host.PaneRef, error)
	Owner(context.Context) ReviewOwner
	Connected() bool
	Ask(context.Context, proto.Interaction) proto.Resolution
}

type StartGrants interface {
	ReportChannel(string) codexdaemon.Report
	RecordChannel(context.Context, bool)
	UnavailableReason(string, string, []string, string, bool) string
	Issue() (string, error)
}

type waitContext struct {
	ID, Excluded string
	Restored     bool
	Cleared      *record.Cleared
	Retry        *record.RetryStart
}

type WaitContext = waitContext

type Records interface {
	WaitContext(context.Context) WaitContext
	Clearing(context.Context) bool
	Bind(string, string)
	Alias(string) string
	Place(context.Context, host.Launcher, string, string) record.StartPlace
	Controls(*proto.Session, string)
	Import(context.Context, string, string, *codexdaemon.PreparedThread) (string, error)
}

type starter struct {
	ReportArgs       []string
	ReportsSupported bool
	UnknownOutcome   error
	VisitorMismatch  error
	Cleanup
	Commands
	Dir      string
	Poll     time.Duration
	Grants   StartGrants
	Records  Records
	Terminal StartTerminal
	Review   ReviewSite
	Shell    Shell
}

type Starter = starter

func (n Starter) WaitThread(ctx context.Context, pane, cwd, prompt string, began time.Time) (string, error) {
	return n.opening(pane, "").Wait(n.Poll, StartWait).Thread(ctx, cwd, prompt, began)
}
