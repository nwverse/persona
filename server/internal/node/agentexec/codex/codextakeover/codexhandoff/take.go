package codexhandoff

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type codexWriterLockKey struct {
	home   string
	thread string
}

const (
	TakeoverPrepare = "session.codex.takeover.prepare"
	TakeoverCommit  = "session.codex.takeover.commit"
	takeoverPlanTTL = 2 * time.Minute
)

type writer struct {
	PID   int
	Start string
}

type Writer = writer

type plan struct {
	proto.CodexTakeover
	Token              string `json:"token"`
	Cwd                string `json:"cwd"`
	TranscriptPath     string `json:"transcript_path"`
	ContinuationPrompt string `json:"continuation_prompt"`
	source             codexdaemon.Source
	writers            []Writer
}

type Plan = plan

// Verification supplies the native writer observations for this handoff.
type Verification interface {
	platformChecks
	Locked(codexdaemon.Source) bool
}

type NativeChecks struct{}

func (NativeChecks) Locked(src codexdaemon.Source) bool {
	return codextakeover.WriterLockHeld(src.Home(), src.Thread())
}

// Held says whether a writer holds src's lock, with a per-pass directory listing of
// <home>/thread-writer-locks. When <thread>.lock is absent from the directory listing, the
// thread cannot hold a writer lock, avoiding per-row os.Open syscalls on every 1s list pass.
// Present lock files are still flock-probed once per pass; nil-pass callers always probe directly.
func (n Driver) Held(src codexdaemon.Source, pass Inspection) bool {
	if src.Home() == "" || src.Thread() == "" {
		return false
	}
	if pass.Locks == nil {
		return n.Verify.Locked(src)
	}
	key := codexWriterLockKey{home: src.Home(), thread: src.Thread()}
	if held, ok := pass.Locks.held[key]; ok {
		return held
	}
	names, ok := pass.Locks.writerFiles(src.Home(), pass.Files)
	held := false
	if !ok || names[src.Thread()+".lock"] {
		held = n.Verify.Locked(src)
	}
	if pass.Locks.held == nil {
		pass.Locks.held = make(map[codexWriterLockKey]bool)
	}
	pass.Locks.held[key] = held
	return held
}

// codexLiveCannotQuit reports whether discoverCodex saw the rollout's current holder as a process that cannot be
// gracefully exited without OS signals (ordinary external terminal, Windows, or app-server).
func (n Driver) QuitBlocked(id string) bool {
	if n.Pool == nil {
		return false
	}
	return n.Pool.QuitBlocked(id)
}

// codexDesktopConflict reports whether a Codex App process could still own or write threads in src.home.
// When fresh is false and pass is non-nil, desktop bus availability is reused from the per-home list pass cache.
func (n Driver) DesktopConflict(src codexdaemon.Source, fresh bool, pass Inspection) bool {
	if src.Home() == "" {
		return true
	}
	if !fresh && pass.Locks != nil {
		if pass.App.Bus(src.Home()) {
			return true
		}
	} else if codexdesktop.CodexDesktopBusAvailable(src.Home()) {
		return true
	}
	if n.Pool == nil {
		return false
	}
	if !fresh {
		return n.Pool.StdioRunning(src.Home())
	}
	procs, complete := n.Pool.Scan()
	if !complete {
		return true
	}
	for _, p := range procs {
		if p.Endpoint == "stdio://" && n.canonical(cmp.Or(p.Home, n.Identity.Home), n.Home) == src.Home() {
			return true
		}
	}
	return false
}

func (n Driver) takeoverSource(id string) (codexdaemon.Source, bool) {
	src, ok := n.Pool.Source(id)
	if !ok || n.Now.Ownership.Reserved(id, src.Thread()) {
		return codexdaemon.Source{}, false
	}
	if _, live := n.Rows.Agent(id); live {
		return codexdaemon.Source{}, false
	}
	o := n.Now.App.Origin(src)
	if (!o.CLI() && !o.Desktop() && !o.Interactive()) || o.Exec() || o.Sub() || o.Parent() != "" || o.Guardian() {
		return codexdaemon.Source{}, false
	}
	if o.CLI() && (src.Path() == "" || !n.Pool.MatchesSourceID(id, src)) {
		return codexdaemon.Source{}, false
	}
	if o.Desktop() && src.Path() == "" {
		if _, hasAppRow := n.Now.App.Cwd(src); !hasAppRow {
			return codexdaemon.Source{}, false
		}
	}
	if _, _, err := n.Pool.Owner(id); !errors.Is(err, codexdaemon.ErrNoOwner) {
		return codexdaemon.Source{}, false
	}
	return src, true
}

func (n Driver) codexEncryptedFailed(id string, m Turn) bool {
	return n.Plans.Failed(id) || codextakeover.EncryptedFailure(m.Failure)
}

// canContinueCodex reports whether this node can at least start a fresh session for continuation.
func (n Driver) canContinueCodex(ctx context.Context) bool {
	if !n.HasHosts {
		return false
	}
	kind := n.Commands.Discovery.Kind(ctx)
	if kind == "" {
		return false
	}
	if err := n.Hosts.Check(kind); err != nil {
		return false
	}
	if proto.RuntimeEngine(kind) {
		return n.HasRuntimes
	}
	_, err := n.Hosts.Launcher(kind)
	return err == nil
}

// The listing is advisory. Preparation and commit both inspect the actual writer and lock again.
func (n Driver) Row(id string, src codexdaemon.Source, m Turn, running bool, pass Inspection) *proto.CodexTakeover {
	o := pass.App.Origin(src)
	if (!o.CLI() && !o.Desktop() && !o.Interactive()) || o.Exec() || o.Sub() || o.Parent() != "" || o.Guardian() {
		return nil
	}
	if o.CLI() && (src.Path() == "" || !n.Pool.MatchesSourceID(id, src)) {
		return nil
	}
	desktop := o.Desktop() || o.SharedStamp() && pass.App.Listed(src)
	if desktop {
		if running {
			return nil
		}
		if src.Path() == "" {
			t, ok := pass.App.Cwd(src)
			if !ok || t == "" || pass.App.History(src) == "" {
				return nil
			}
		} else if m.Cwd == "" {
			if rm, ok := codexhistory.MetaOfIn(src.Home(), src.Path(), pass.History); !ok || rm.Cwd == "" {
				return nil
			}
		}
	}
	_, hostErr := n.Hosts.Select(context.Background())
	hasShared := n.Pool.SharedRemote(src.Home(), pass.Files.RealPath) != nil
	canResumeTarget := hostErr == nil || hasShared
	if !canResumeTarget && !n.canContinueCodex(context.Background()) {
		return nil
	}
	state := &proto.CodexTakeover{Running: running, CanResume: canResumeTarget, AppOwned: desktop}
	encryptedFailed := n.codexEncryptedFailed(id, m)
	var desktopAppRunning, desktopComplete bool
	if desktop {
		if pass.Locks != nil {
			desktopAppRunning = pass.App.Running(src.Home())
			desktopComplete = true
		} else {
			desktopAppRunning, desktopComplete = n.Pool.AppRunningNow(src.Home())
		}
	}
	writerLockHeld := n.OS.Held(src, pass)
	decision := codextakeover.DecideRow(codextakeover.NewRowFacts(
		running, encryptedFailed, canResumeTarget, desktop,
		desktopAppRunning, desktopComplete,
		src.Path() == "" || src.Thread() != id || codexdesktop.TurnRunning(src.Path(), m.Open) || writerLockHeld,
		writerLockHeld,
		runtime.GOOS == "windows" || n.QuitBlocked(id),
	))
	state.Running = decision.Running()
	state.CanResume = decision.CanResume()
	state.Reason = decision.Reason()
	return state
}

// prepareCodexTakeover shows what a takeover of session id would do and keeps it for one confirmation.
func (n Driver) Prepare(ctx context.Context, id string) (*Plan, error) {
	src, ok := n.takeoverSource(id)
	if !ok {
		return nil, codexdaemon.TakeoverRefusal("unsupported")
	}
	if _, err := n.Hosts.Select(ctx); err != nil && n.Pool.SharedRemote(src.Home(), nil) == nil && !n.canContinueCodex(ctx) {
		return nil, err
	}
	plan := Plan{TranscriptPath: src.Path(), source: src}
	if src.Path() != "" {
		st, err := os.Stat(src.Path())
		if err != nil {
			return nil, err
		}
		plan.Cwd = n.Sessions.Turn(src.Path(), st).Cwd
	} else if t, ok := n.Now.App.Cwd(src); ok {
		_ = n.Sessions.RefreshHistory(id)
		plan.TranscriptPath, plan.Cwd = n.Now.App.History(src), t
	}
	if plan.TranscriptPath == "" || plan.Cwd == "" {
		return nil, codexdaemon.TakeoverRefusal("unsupported")
	}
	state := n.Row(id, src, n.takeoverMeta(plan.TranscriptPath), false, n.Now)
	if state == nil {
		return nil, codexdaemon.TakeoverRefusal("unsupported")
	}
	writers, err := n.OS.Writers(src)
	unavailable := err != nil
	state.Running = len(writers) > 0
	if !state.Running && n.OS.Held(src, n.Now) {
		state.Running, unavailable = true, true
	}
	if state.AppOwned && (state.Running || n.takeoverMeta(src.Path()).desktopRunning(src.Path()) || n.Pool.Connecting(src.Home())) {
		unavailable = true
	}
	if state.Running && (runtime.GOOS == "windows" || n.QuitBlocked(id)) {
		unavailable = true
	}
	if state.Running && state.CanResume && !unavailable {
		_, err := n.OS.PrepareQuit(ctx, writers[0])
		unavailable = err != nil
	}
	if unavailable {
		state.CanResume, state.Reason = false, "unavailable"
	}
	messages, err := codextakeover.Continuation(plan.TranscriptPath)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	plan.CodexTakeover, plan.Token, plan.writers = *state, newUUID(), writers
	plan.ContinuationPrompt = prompts.RenderCodexContinuation(prompts.CodexContinuation{Path: plan.TranscriptPath, Messages: messages})
	n.Plans.Issue(plan.Token, id, plan, now, now.Add(takeoverPlanTTL))
	return &plan, nil
}

// takeoverMeta is what the transcript at path says, nothing when it cannot be read.
func (n Driver) takeoverMeta(path string) Turn {
	if st, err := os.Stat(path); path != "" && err == nil {
		return n.Sessions.Turn(path, st)
	}
	return Turn{}
}

func (n Driver) Commit(ctx context.Context, id, token string, confirm bool) (session *proto.Session, err error) {
	defer n.Exec.Writes().Take(id)()
	defer func() {
		if err != nil && codextakeover.EncryptedFailure(err.Error()) {
			n.Plans.Fail(id)
			session, err = nil, codexdaemon.TakeoverRefusal("continue_only")
		}
	}()
	plan, ok := n.Plans.Consume(token, id, time.Now())
	if !ok {
		return nil, codexdaemon.TakeoverRefusal("expired")
	}
	if key := codextakeover.Uncovered(plan.CodexTakeover, confirm); key != "" {
		return nil, codexdaemon.TakeoverRefusal(key)
	}
	src, ok := n.takeoverSource(id)
	if !ok || src != plan.source || src.Path() == "" || !n.Pool.MatchesSourceID(id, src) {
		return nil, codexdaemon.TakeoverRefusal("changed")
	}
	if n.takeoverDesktopConflict(src) {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	hostCtx, hostErr := n.Hosts.Select(ctx)
	var shared *codexdaemon.Remote
	if hostErr != nil {
		if shared = n.Pool.SharedRemote(src.Home(), nil); shared == nil {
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
	stop := n.OS.Stop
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
		return n.takeoverWritersAre(src, nil) && !n.OS.Held(src, n.Now) && !n.takeoverDesktopConflict(src)
	}
	if !released() {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	if err := codextakeover.SettledTranscript(ctx, src.Path(), codexdaemon.TakeoverRefusal("writer_busy")); err != nil {
		return nil, err
	}
	if !released() {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	if err := n.Sessions.Restore(ctx, id); err != nil {
		return nil, err
	}
	src = src.WithPath(cmp.Or(n.Identity.Path(id), src.Path()))
	if hostErr != nil {
		// No terminal engine launcher is available: cold-activate directly on the shared app-server.
		return n.takeOverCold(ctx, shared, id, src, plan.Cwd)
	}
	return n.takeOverInTab(hostCtx, id, src, plan.Cwd, argv)
}

// takeoverWritersAre reports whether exactly the writers in want write src's thread now. One that cannot be told is not.
func (n Driver) takeoverWritersAre(src codexdaemon.Source, want []Writer) bool {
	current, err := n.OS.Writers(src)
	return err == nil && slices.Equal(current, want)
}

func (n Driver) takeoverDesktopConflict(src codexdaemon.Source) bool {
	return n.desktopOrigin(src) && n.DesktopConflict(src, true, n.Now)
}

// takeoverAppQuit refuses while the Codex App runs, or may run.
func (n Driver) takeoverAppQuit(src codexdaemon.Source) error {
	running, complete := n.Pool.AppRunningNow(src.Home())
	switch {
	case running:
		return codexdaemon.TakeoverRefusal("app_running")
	case !complete:
		return codexdaemon.TakeoverRefusal("unavailable")
	}
	return nil
}

// takeoverAppClosed refuses a thread the Codex App still has a hand in.
func (n Driver) takeoverAppClosed(src codexdaemon.Source) error {
	if n.Pool.Connecting(src.Home()) {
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
func (n Driver) takeoverEntry(ctx context.Context, id string, plan Plan) (argv []string, err error) {
	src, shared := plan.source, n.OS.Shared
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
func (n Driver) takeOverCold(ctx context.Context, shared *codexdaemon.Remote, id string, src codexdaemon.Source, cwd string) (*proto.Session, error) {
	if err := shared.ColdResume(ctx, id, src, cwd); err != nil {
		return nil, err
	}
	for _, s := range n.Sessions.List() {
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
func (n Driver) takeOverInTab(ctx context.Context, id string, src codexdaemon.Source, cwd string, argv []string) (*proto.Session, error) {
	launch, err := n.Hosts.Launcher(n.Commands.Discovery.Kind(ctx))
	if err != nil {
		return nil, err
	}
	ws, err := n.Tabs.Workspace(ctx, launch, cwd)
	if err != nil {
		return nil, err
	}
	argv = codextakeover.HomeArgv(argv, src.Home(), n.canonical(n.Identity.Home, n.Home))

	if err := n.Tabs.Open(ctx, launch, id, cwd, argv, ws); err != nil {
		return nil, err
	}
	a, ok := n.Rows.Agent(id)
	if !ok {
		return nil, codexdaemon.TakeoverRefusal("writer_busy")
	}
	// A running TUI is not yet a usable resumed thread: the requested folder may still need its trust dialog answered
	// before the remote app-server loads it.
	if err := n.Wait(ctx, id, a.PaneID); err != nil {
		return nil, err
	}
	n.State.TakeOverCodex(id, "codex", cwd, a.PaneID)
	if a, ok = n.Rows.Agent(id); !ok {
		return nil, nil
	}
	return n.Rows.SessionRow(id, a), nil
}

// Takeover has its own budget for joining an existing thread on the shared server.
const codexTakeoverWait = 60 * time.Second

func (n Driver) Wait(ctx context.Context, id, pane string) error {
	wait, cancel := context.WithTimeout(ctx, codexTakeoverWait)
	defer cancel()
	for {
		if err := n.Tabs.WaitBox(wait, pane, codexTakeoverWait); err != nil {
			if wait.Err() != nil {
				return codexdaemon.TakeoverRefusal("not_ready")
			}
			return err
		}
		// The TUI can briefly draw an empty composer before its trust dialog.
		// Only the original thread loaded and joined on the shared server proves readiness.
		if c, thread, err := n.Pool.Owner(id); err == nil {
			if !thread.Joined() {
				if err := c.Join(wait, id, false); err != nil {
					return err
				}
			}
			if route, _ := n.Pool.Route(id, n.State, n.Commands.Discovery.Argv); route == codexdaemon.RouteAppServer {
				return nil
			}
		} else if !errors.Is(err, codexdaemon.ErrNoOwner) {
			return err
		}
		if !hooks.SleepContext(wait, codexterminal.StartPoll) {
			return codexdaemon.TakeoverRefusal("not_ready")
		}
	}
}

func (n Driver) Writers(src codexdaemon.Source) ([]Writer, error) {
	hostproc.InvalidateProcSnapshot()
	procs, complete := n.Pool.Scan()
	files, read := n.Sessions.OpenFiles(procs)
	if !complete || !read {
		return nil, codexdaemon.TakeoverRefusal("unavailable")
	}
	writers, blocked := codextakeover.CorrelateWriters(procs, files, src.Home(), src.Thread(),
		codexdesktop.PathWithin, codexhistory.RolloutThreadID, procinfo.StartMark)
	if blocked != "" {
		return nil, codexdaemon.TakeoverRefusal(blocked)
	}
	out := make([]Writer, 0, len(writers))
	for _, w := range writers {
		out = append(out, Writer{PID: w.PID(), Start: w.Start()})
	}
	return out, nil
}

func (n Driver) Shared(ctx context.Context, src codexdaemon.Source) ([]string, error) {
	socket := filepath.Join(src.Home(), "app-server-control", "app-server-control.sock")
	if _, err := codexdaemon.SocketPath(socket); err != nil {
		dir := n.Pool.DaemonDir()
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
	n.Pool.Discover()
	argv := []string{"codex", "--remote", "unix://" + socket}
	if src.Home() != "" && src.Home() != n.canonical(n.Identity.Home, n.Home) {
		argv = append([]string{"CODEX_HOME=" + src.Home()}, argv...)
	}
	return argv, nil
}

func (n Driver) Call(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		SessionID   string `json:"session_id"`
		Token       string `json:"token"`
		ConfirmStop bool   `json:"confirm_stop"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	if method == TakeoverPrepare {
		return n.Prepare(ctx, p.SessionID)
	}
	s, err := n.Commit(ctx, p.SessionID, p.Token, p.ConfirmStop)
	return map[string]*proto.Session{"session": s}, err
}

func (m Turn) desktopRunning(path string) bool {
	return codexdesktop.TurnRunning(path, m.Open)
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type LockCache struct {
	held           map[codexWriterLockKey]bool
	writerLockDirs map[string]writerLockDirEntry
}

type writerLockDirEntry struct {
	names map[string]bool
	ok    bool
}

func (p *LockCache) writerFiles(home string, files Files) (map[string]bool, bool) {
	if p.writerLockDirs == nil {
		p.writerLockDirs = make(map[string]writerLockDirEntry)
	}
	if entry, seen := p.writerLockDirs[home]; seen {
		return entry.names, entry.ok
	}
	lockDir := filepath.Join(home, "thread-writer-locks")
	names, err := files.DirectoryEntries(lockDir)
	switch {
	case err == nil:
		set := make(map[string]bool, len(names))
		for _, name := range names {
			set[name] = true
		}
		p.writerLockDirs[home] = writerLockDirEntry{names: set, ok: true}
		return set, true
	case errors.Is(err, os.ErrNotExist):
		// A missing lock directory means no lock files exist in this pass.
		p.writerLockDirs[home] = writerLockDirEntry{ok: true}
		return nil, true
	default:
		// Permission or I/O error: fall back to direct os.Open probes (which fail closed as held).
		p.writerLockDirs[home] = writerLockDirEntry{ok: false}
		return nil, false
	}
}

func (n Driver) desktopOrigin(src codexdaemon.Source) bool {
	o := n.Now.Files.Origin(src.Path())
	return o.Desktop() || o.SharedStamp() && n.Now.App.Listed(src)
}

func (n Driver) CLIClosed(src codexdaemon.Source) bool {
	hostproc.InvalidateProcSnapshot()
	open, complete := n.OpenNow(src.Path(), true)
	return !open && complete
}

// IsCall recognizes takeover requests before ordinary session admission.
func IsCall(method string) bool { return method == TakeoverPrepare || method == TakeoverCommit }
