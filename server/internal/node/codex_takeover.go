package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	codexTakeoverPrepare = "session.codex.takeover.prepare"
	codexTakeoverCommit  = "session.codex.takeover.commit"
	takeoverPlanTTL      = 2 * time.Minute
	takeoverExitWait     = 20 * time.Second
)

type codexWriter struct {
	PID   int
	Start string
}

type codexTakeoverPlan struct {
	proto.CodexTakeover
	Token              string `json:"token"`
	Cwd                string `json:"cwd"`
	TranscriptPath     string `json:"transcript_path"`
	ContinuationPrompt string `json:"continuation_prompt"`
	source             codexdaemon.Source
	writers            []codexWriter
}

type codexTakeovers struct {
	codextakeover.Book[codexTakeoverPlan]
	// Tests replace the OS boundary, never the confirmation and identity checks.
	writers  func(codexdaemon.Source) ([]codexWriter, error)
	shared   func(context.Context, codexdaemon.Source) ([]string, error)
	stop     func(context.Context, codexWriter) error
	lockHeld func(codexdaemon.Source) bool
}

// probeCodexWriterLock is codexWriterLockHeldOS, indirected so tests can count OS flock probes.
var probeCodexWriterLock = codexWriterLockHeldOS

// codexWriterLockHeldIn says whether a writer holds src's lock, with a per-pass directory listing of
// <home>/thread-writer-locks. When <thread>.lock is absent from the directory listing, the
// thread cannot hold a writer lock, avoiding per-row os.Open syscalls on every 1s list pass.
// Present lock files are still flock-probed once per pass; nil-pass callers always probe directly.
func (n *Node) codexWriterLockHeldIn(src codexdaemon.Source, pass *codexRound) bool {
	if n != nil && n.takeovers.lockHeld != nil {
		return n.takeovers.lockHeld(src)
	}
	if src.Home() == "" || src.Thread() == "" {
		return false
	}
	if pass == nil {
		return probeCodexWriterLock(src)
	}
	key := codexWriterLockKey{home: src.Home(), thread: src.Thread()}
	if held, ok := pass.writerLocks[key]; ok {
		return held
	}
	names, ok := pass.writerLockNames(src.Home())
	held := false
	if !ok || names[src.Thread()+".lock"] {
		held = probeCodexWriterLock(src)
	}
	if pass.writerLocks == nil {
		pass.writerLocks = make(map[codexWriterLockKey]bool)
	}
	pass.writerLocks[key] = held
	return held
}

// codexLiveCannotQuit reports whether discoverCodex saw the rollout's current holder as a process that cannot be
// gracefully exited without OS signals (ordinary external terminal, Windows, or app-server).
func (n *Node) codexLiveCannotQuit(id string) bool {
	if n == nil || n.codexPool == nil {
		return false
	}
	return n.codexPool.QuitBlocked(id)
}

// codexDesktopConflict reports whether a Codex App process could still own or write threads in src.home.
// When fresh is false and pass is non-nil, desktop bus availability is reused from the per-home list pass cache.
func (n *Node) codexDesktopConflict(src codexdaemon.Source, fresh bool, pass *codexRound) bool {
	if src.Home() == "" {
		return true
	}
	if !fresh && pass != nil {
		if pass.desktopBusAvailable(src.Home()) {
			return true
		}
	} else if codexdesktop.CodexDesktopBusAvailable(src.Home()) {
		return true
	}
	if n == nil || n.codexPool == nil {
		return false
	}
	if !fresh {
		return n.codexPool.StdioRunning(src.Home())
	}
	procs, complete := n.codexPool.Scan()
	if !complete {
		return true
	}
	for _, p := range procs {
		if p.Endpoint == "stdio://" && canonicalCodexHome(firstNonEmpty(p.Home, n.codexHome()), n.home) == src.Home() {
			return true
		}
	}
	return false
}

func (n *Node) takeoverSource(id string) (codexdaemon.Source, bool) {
	src, ok := n.codexPool.Source(id)
	if !ok || n.codexBlocked(id) || n.isAssistantSession(id) || n.ownedAssistantSource(src.Thread()) {
		return codexdaemon.Source{}, false
	}
	if _, live := n.agent(id); live {
		return codexdaemon.Source{}, false
	}
	o := codexThreadOriginIn(src, nil)
	if (!o.CLI() && !o.Desktop() && !o.Interactive()) || o.Exec() || o.Sub() || o.Parent() != "" || o.Guardian() {
		return codexdaemon.Source{}, false
	}
	if o.CLI() && (src.Path() == "" || !n.codexPool.MatchesSourceID(id, src)) {
		return codexdaemon.Source{}, false
	}
	if o.Desktop() && src.Path() == "" {
		if _, hasAppRow := codexAppThreadOfIn(src, nil); !hasAppRow {
			return codexdaemon.Source{}, false
		}
	}
	if _, _, err := n.codexPool.Owner(id); !errors.Is(err, codexdaemon.ErrNoOwner) {
		return codexdaemon.Source{}, false
	}
	return src, true
}

func (n *Node) codexEncryptedFailed(id string, m quickMeta) bool {
	return n.takeovers.Failed(id) || encryptedCodexFailure(m.turnErr.code+" "+m.turnErr.text)
}

// takeoverHost selects an enabled terminal host.Launcher (herdr, herdr-core, Orca, tern, ...): the start's host first,
// then the engine set's. Orca resumes a Codex thread as herdr does since #17044 (resumeCodex: a new terminal in the
// worktree holding the thread's directory); before that a takeover never went to Orca, and an Orca-only computer had no
// terminal engine for it.
func (n *Node) takeoverHost(ctx context.Context) (context.Context, error) {
	if n == nil || n.hosts == nil {
		return ctx, termflow.NoEngineRefusal()
	}
	var candidates []string
	if start := n.StartKind(ctx); start != "" && !proto.RuntimeEngine(start) {
		candidates = append(candidates, start)
	}
	for _, kind := range n.engineChoice().Hosts {
		if kind == "" || proto.RuntimeEngine(kind) || slices.Contains(candidates, kind) {
			continue
		}
		candidates = append(candidates, kind)
	}
	var firstErr error
	for _, kind := range candidates {
		if err := n.checkStartHost(kind); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if _, err := hostCapFor[host.Launcher](n, kind); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		return withStartHost(ctx, kind), nil
	}
	if firstErr != nil {
		return ctx, firstErr
	}
	return ctx, termflow.NoEngineRefusal()
}

// canContinueCodex reports whether this node can at least start a fresh session for continuation.
func (n *Node) canContinueCodex(ctx context.Context) bool {
	if n == nil || n.hosts == nil {
		return false
	}
	kind := n.StartKind(ctx)
	if kind == "" {
		return false
	}
	if err := n.checkStartHost(kind); err != nil {
		return false
	}
	if proto.RuntimeEngine(kind) {
		return n.runtimes != nil
	}
	_, err := hostCapFor[host.Launcher](n, kind)
	return err == nil
}

// The listing is advisory. Preparation and commit both inspect the actual writer and lock again.
func (n *Node) codexTakeoverRowIn(id string, src codexdaemon.Source, m quickMeta, running bool, pass *codexRound) *proto.CodexTakeover {
	o := codexThreadOriginIn(src, pass)
	if (!o.CLI() && !o.Desktop() && !o.Interactive()) || o.Exec() || o.Sub() || o.Parent() != "" || o.Guardian() {
		return nil
	}
	if o.CLI() && (src.Path() == "" || !n.codexPool.MatchesSourceID(id, src)) {
		return nil
	}
	desktop := desktopOriginThread(o, src, pass)
	if desktop {
		if running {
			return nil
		}
		if src.Path() == "" {
			t, ok := codexAppThreadOfIn(src, pass.rolloutFacts())
			if !ok || t.Cwd == "" || n.codexAppHistoryPath(src, pass.rolloutFacts()) == "" {
				return nil
			}
		} else if m.cwd == "" {
			if rm, ok := metaOfIn(src.Home(), src.Path(), pass.rolloutFacts()); !ok || rm.cwd == "" {
				return nil
			}
		}
	}
	_, hostErr := n.takeoverHost(context.Background())
	hasShared := n.codexPool.SharedRemote(src.Home(), pass.rolloutFacts().files().realPath) != nil
	canResumeTarget := hostErr == nil || hasShared
	if !canResumeTarget && !n.canContinueCodex(context.Background()) {
		return nil
	}
	state := &proto.CodexTakeover{Running: running, CanResume: canResumeTarget, AppOwned: desktop}
	encryptedFailed := n.codexEncryptedFailed(id, m)
	var desktopAppRunning, desktopComplete bool
	if desktop {
		if pass != nil {
			desktopAppRunning = pass.desktopRunning(n, src.Home())
			desktopComplete = true
		} else {
			desktopAppRunning, desktopComplete = n.codexPool.AppRunningNow(src.Home())
		}
	}
	writerLockHeld := n.codexWriterLockHeldIn(src, pass)
	decision := codextakeover.DecideRow(codextakeover.NewRowFacts(
		running, encryptedFailed, canResumeTarget, desktop,
		desktopAppRunning, desktopComplete,
		src.Path() == "" || src.Thread() != id || codexdesktop.TurnRunning(src.Path(), m.turnOpen && !m.turnClosed) || writerLockHeld,
		writerLockHeld,
		runtime.GOOS == "windows" || n.codexLiveCannotQuit(id),
	))
	state.Running = decision.Running()
	state.CanResume = decision.CanResume()
	state.Reason = decision.Reason()
	return state
}

func encryptedCodexFailure(text string) bool {
	return codextakeover.EncryptedFailure(text)
}

// prepareCodexTakeover shows what a takeover of session id would do and keeps it for one confirmation.
func (n *Node) prepareCodexTakeover(ctx context.Context, id string) (*codexTakeoverPlan, error) {
	src, ok := n.takeoverSource(id)
	if !ok {
		return nil, codexdaemon.TakeoverRefusal("unsupported")
	}
	if _, err := n.takeoverHost(ctx); err != nil && n.codexPool.SharedRemote(src.Home(), nil) == nil && !n.canContinueCodex(ctx) {
		return nil, err
	}
	plan := codexTakeoverPlan{TranscriptPath: src.Path(), source: src}
	if src.Path() != "" {
		st, err := os.Stat(src.Path())
		if err != nil {
			return nil, err
		}
		plan.Cwd = n.meta(src.Path(), st).cwd
	} else if t, ok := codexAppThreadOfIn(src, nil); ok {
		_ = n.refreshCodexAppHistory(id)
		plan.TranscriptPath, plan.Cwd = n.codexAppHistoryPath(src, nil), t.Cwd
	}
	if plan.TranscriptPath == "" || plan.Cwd == "" {
		return nil, codexdaemon.TakeoverRefusal("unsupported")
	}
	state := n.codexTakeoverRowIn(id, src, n.takeoverMeta(plan.TranscriptPath), false, nil)
	if state == nil {
		return nil, codexdaemon.TakeoverRefusal("unsupported")
	}
	writers, err := n.takeoverWriters(src)
	unavailable := err != nil
	state.Running = len(writers) > 0
	if !state.Running && n.codexWriterLockHeldIn(src, nil) {
		state.Running, unavailable = true, true
	}
	if state.AppOwned && (state.Running || n.takeoverMeta(src.Path()).desktopRunning(src.Path()) || n.codexPool.Connecting(src.Home())) {
		unavailable = true
	}
	if state.Running && (runtime.GOOS == "windows" || n.codexLiveCannotQuit(id)) {
		unavailable = true
	}
	if state.Running && state.CanResume && !unavailable && n.takeovers.stop == nil {
		_, err := n.prepareCodexWriterQuit(ctx, writers[0])
		unavailable = err != nil
	}
	if unavailable {
		state.CanResume, state.Reason = false, "unavailable"
	}
	messages, err := codexContinuation(plan.TranscriptPath)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	plan.CodexTakeover, plan.Token, plan.writers = *state, newUUID(), writers
	plan.ContinuationPrompt = prompts.RenderCodexContinuation(prompts.CodexContinuation{Path: plan.TranscriptPath, Messages: messages})
	n.takeovers.Issue(plan.Token, id, plan, now, now.Add(takeoverPlanTTL))
	return &plan, nil
}

// takeoverMeta is what the transcript at path says, nothing when it cannot be read.
func (n *Node) takeoverMeta(path string) quickMeta {
	if st, err := os.Stat(path); path != "" && err == nil {
		return n.meta(path, st)
	}
	return quickMeta{}
}

func (n *Node) commitCodexTakeover(ctx context.Context, id, token string, confirm bool) (session *proto.Session, err error) {
	defer n.execution().Writes().Take(id)()
	defer func() {
		if err != nil && encryptedCodexFailure(err.Error()) {
			n.takeovers.Fail(id)
			session, err = nil, codexdaemon.TakeoverRefusal("continue_only")
		}
	}()
	plan, ok := n.takeovers.Consume(token, id, time.Now())
	if !ok {
		return nil, codexdaemon.TakeoverRefusal("expired")
	}
	if key := codextakeover.Uncovered(plan.CodexTakeover, confirm); key != "" {
		return nil, codexdaemon.TakeoverRefusal(key)
	}
	src, ok := n.takeoverSource(id)
	if !ok || src != plan.source || src.Path() == "" || !n.codexPool.MatchesSourceID(id, src) {
		return nil, codexdaemon.TakeoverRefusal("changed")
	}
	if n.takeoverDesktopConflict(src) {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	hostCtx, hostErr := n.takeoverHost(ctx)
	var shared *codexdaemon.Remote
	if hostErr != nil {
		if shared = n.codexPool.SharedRemote(src.Home(), nil); shared == nil {
			return nil, hostErr
		}
	}
	if plan.AppOwned {
		if err := n.takeoverAppClosed(src); err != nil {
			return nil, err
		}
	}
	if !n.takeoverWritersAre(src, plan.writers) {
		return nil, codexdaemon.TakeoverRefusal("changed")
	}
	var argv []string
	if hostErr == nil {
		if argv, err = n.takeoverEntry(hostCtx, id, plan); err != nil {
			return nil, err
		}
	}
	stop := n.takeovers.stop
	if stop == nil {
		stop = n.stopCodexWriter
	}
	for _, writer := range plan.writers {
		if !confirm {
			return nil, codexdaemon.TakeoverRefusal("confirmation_required")
		}
		if err := stop(ctx, writer); err != nil {
			return nil, err
		}
	}
	// Released before the transcript is looked at, and still once it has settled.
	released := func() bool {
		return n.takeoverWritersAre(src, nil) && !n.codexWriterLockHeldIn(src, nil) && !n.takeoverDesktopConflict(src)
	}
	if !released() {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	if err := settledTakeoverTranscript(ctx, src.Path(), codexdaemon.TakeoverRefusal("writer_busy")); err != nil {
		return nil, err
	}
	if !released() {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	if err := n.restoreArchivedCodex(ctx, id); err != nil {
		return nil, err
	}
	src = src.WithPath(firstNonEmpty(n.codexPath(id), src.Path()))
	if hostErr != nil {
		// No terminal engine launcher is available: cold-activate directly on the shared app-server.
		return n.takeOverCold(ctx, shared, id, src, plan.Cwd)
	}
	return n.takeOverInTab(hostCtx, id, src, plan.Cwd, argv)
}

// takeoverWritersAre reports whether exactly the writers in want write src's thread now. One that cannot be told is not.
func (n *Node) takeoverWritersAre(src codexdaemon.Source, want []codexWriter) bool {
	current, err := n.takeoverWriters(src)
	return err == nil && slices.Equal(current, want)
}

func (n *Node) takeoverDesktopConflict(src codexdaemon.Source) bool {
	return desktopOriginThread(readCodexOriginIn(src.Path(), nil), src, nil) && n.codexDesktopConflict(src, true, nil)
}

// takeoverAppQuit refuses while the Codex App runs, or may run.
func (n *Node) takeoverAppQuit(src codexdaemon.Source) error {
	running, complete := n.codexPool.AppRunningNow(src.Home())
	switch {
	case running:
		return codexdaemon.TakeoverRefusal("app_running")
	case !complete:
		return codexdaemon.TakeoverRefusal("unavailable")
	}
	return nil
}

// takeoverAppClosed refuses a thread the Codex App still has a hand in.
func (n *Node) takeoverAppClosed(src codexdaemon.Source) error {
	if n.codexPool.Connecting(src.Home()) {
		return codexdaemon.TakeoverRefusal("writer_busy")
	}
	if err := n.takeoverAppQuit(src); err != nil {
		return err
	}
	if _, err := os.Stat(src.Path()); err != nil {
		return codexdaemon.TakeoverRefusal("changed")
	}
	if n.takeoverMeta(src.Path()).desktopRunning(src.Path()) {
		return codexdaemon.TakeoverRefusal("writer_busy")
	}
	return nil
}

// takeoverEntry proves that a shared entry can be used before the old terminal is interrupted, and that nothing changed
// while it came up: a replacement writer is never signaled with an old confirmation.
func (n *Node) takeoverEntry(ctx context.Context, id string, plan codexTakeoverPlan) (argv []string, err error) {
	src, shared := plan.source, n.takeovers.shared
	if shared == nil {
		shared = n.sharedTakeoverCodex
	}
	if argv, err = shared(ctx, src); err != nil {
		return nil, err
	}
	if src.Thread() != id && src.Home() != "" && !codextakeover.HasLeadingEnvArg(argv, "CODEX_HOME") {
		argv = append([]string{"CODEX_HOME=" + src.Home()}, argv...)
	}
	if plan.AppOwned {
		if err := n.takeoverAppQuit(src); err != nil {
			return nil, err
		}
	}
	if !n.takeoverWritersAre(src, plan.writers) {
		return nil, codexdaemon.TakeoverRefusal("changed")
	}
	return argv, nil
}

// takeOverCold has the shared app-server load the thread, without a terminal.
func (n *Node) takeOverCold(ctx context.Context, shared *codexdaemon.Remote, id string, src codexdaemon.Source, cwd string) (*proto.Session, error) {
	if err := shared.ColdResume(ctx, id, src, cwd); err != nil {
		return nil, err
	}
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SessionID == id {
			return &s, nil
		}
	}
	return &proto.Session{
		SessionID:        id,
		Agent:            "codex",
		SourceKind:       "codex_app_server",
		SourceInstanceID: shared.Spec().ID,
		SourceThreadID:   src.Thread(),
		Cwd:              cwd,
		Status:           proto.StatusDone,
		Attached:         true,
		Capabilities:     &proto.SessionCapabilities{Read: true, Send: true, Attach: true, Approve: true},
	}, nil
}

// takeOverInTab resumes the thread in a new tab: the source terminal is neither adopted nor typed into.
func (n *Node) takeOverInTab(ctx context.Context, id string, src codexdaemon.Source, cwd string, argv []string) (*proto.Session, error) {
	launch, err := n.launcherFor(n.StartKind(ctx))
	if err != nil {
		return nil, err
	}
	ws, err := n.workspaceFor(ctx, launch, cwd)
	if err != nil {
		return nil, err
	}
	argv = codextakeover.HomeArgv(argv, src.Home(), canonicalCodexHome(n.codexHome(), n.home))
	st := codexResume{launcher: "codex", cwd: cwd}
	if err := n.resumeCodex(ctx, launch, id, st, argv, "", ws, n.resumeTabName(id)); err != nil {
		return nil, err
	}
	a, ok := n.agent(id)
	if !ok {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	// A running TUI is not yet a usable resumed thread: the requested folder may still need its trust dialog answered
	// before the remote app-server loads it.
	if err := n.waitCodexTakeover(ctx, id, a.PaneID); err != nil {
		return nil, err
	}
	n.state.TakeOverCodex(id, st.launcher, st.cwd, a.PaneID)
	if a, ok = n.agent(id); !ok {
		return nil, nil
	}
	return n.sessionFor(id, a), nil
}

// Takeover has its own budget for joining an existing thread on the shared server.
const codexTakeoverWait = 60 * time.Second

func (n *Node) waitCodexTakeover(ctx context.Context, id, pane string) error {
	wait, cancel := context.WithTimeout(ctx, codexTakeoverWait)
	defer cancel()
	for {
		if err := n.waitCodexBox(wait, pane, codexTakeoverWait); err != nil {
			if wait.Err() != nil {
				return codexdaemon.TakeoverRefusal("not_ready")
			}
			return err
		}
		// The TUI can briefly draw an empty composer before its trust dialog.
		// Only the original thread loaded and joined on the shared server proves readiness.
		if c, thread, err := n.codexPool.Owner(id); err == nil {
			if !thread.Joined() {
				if err := c.Join(wait, id, false); err != nil {
					return err
				}
			}
			if route, _ := n.codexPool.Route(id, n.state, n.codexArgv); route == codexdaemon.RouteAppServer {
				return nil
			}
		} else if !errors.Is(err, codexdaemon.ErrNoOwner) {
			return err
		}
		if !sleepCtx(wait, codexStartPoll) {
			return codexdaemon.TakeoverRefusal("not_ready")
		}
	}
}

func (n *Node) takeoverWriters(src codexdaemon.Source) ([]codexWriter, error) {
	if n.takeovers.writers != nil {
		return n.takeovers.writers(src)
	}
	// Discovery's shared process snapshot lasts ten seconds, which is unsafe at a writer handoff.
	hostproc.InvalidateProcSnapshot()
	procs, complete := n.codexPool.Scan()
	files, read := scanOpenRollouts(procs)
	if !complete || !read {
		return nil, codexdaemon.TakeoverRefusal("unavailable")
	}
	writers, blocked := codextakeover.CorrelateWriters(procs, files, src.Home(), src.Thread(),
		codexdesktop.PathWithin, rolloutThreadID, procStartMark)
	if blocked != "" {
		return nil, codexdaemon.TakeoverRefusal(blocked)
	}
	out := make([]codexWriter, 0, len(writers))
	for _, w := range writers {
		out = append(out, codexWriter{PID: w.PID(), Start: w.Start()})
	}
	return out, nil
}

func (n *Node) sharedTakeoverCodex(ctx context.Context, src codexdaemon.Source) ([]string, error) {
	socket := filepath.Join(src.Home(), "app-server-control", "app-server-control.sock")
	if _, err := codexdaemon.SocketPath(socket); err != nil {
		dir := n.codexPool.DaemonDir()
		if dir == "" {
			return nil, codexdaemon.TakeoverRefusal("shared_unavailable")
		}
		start, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(start, "codex", "app-server", "daemon", "start")
		cmd.Dir = dir
		cmd.Env = append(modelswitch.WithoutEnv(os.Environ(), []string{"CODEX_HOME"}), "CODEX_HOME="+src.Home())
		// Output may contain local account/configuration details; it must not reach the API.
		if err := cmd.Run(); err != nil {
			return nil, codexdaemon.TakeoverRefusal("shared_unavailable")
		}
	}
	if _, _, err := codexdaemon.ValidateEndpoint("unix://" + socket); err != nil {
		return nil, codexdaemon.TakeoverRefusal("shared_unavailable")
	}
	n.codexPool.Discover()
	argv := []string{"codex", "--remote", "unix://" + socket}
	if src.Home() != "" && src.Home() != canonicalCodexHome(n.codexHome(), n.home) {
		argv = append([]string{"CODEX_HOME=" + src.Home()}, argv...)
	}
	return argv, nil
}

func settledTakeoverTranscript(ctx context.Context, path string, busy error) error {
	return codextakeover.SettledTranscript(ctx, path, busy)
}

// Only bounded plain conversation excerpts cross into the new Agent. Tool arguments,
// system instructions, and encrypted compacted input are not copied into its prompt.
func codexContinuation(path string) ([]prompts.CodexContinuationMessage, error) {
	return codextakeover.Continuation(path)
}

func (n *Node) codexTakeoverCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		SessionID   string `json:"session_id"`
		Token       string `json:"token"`
		ConfirmStop bool   `json:"confirm_stop"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	if method == codexTakeoverPrepare {
		return n.prepareCodexTakeover(ctx, p.SessionID)
	}
	s, err := n.commitCodexTakeover(ctx, p.SessionID, p.Token, p.ConfirmStop)
	return map[string]any{"session": s}, err
}

func (m quickMeta) desktopRunning(path string) bool {
	return codexdesktop.TurnRunning(path, m.turnOpen && !m.turnClosed)
}
