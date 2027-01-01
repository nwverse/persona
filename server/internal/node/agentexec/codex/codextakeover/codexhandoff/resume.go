package codexhandoff

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexresume"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

const ResumeRefused = "codex_resume"

// A tab that did not confirm a resume may still come up. A second start
// during this interval would give the same thread two writers.
const resumeHold = 2 * time.Minute

var unconfirmed sync.Map // thread ID to ResumeAttempt

// ResumeAttempt captures the attempt seen before inspecting the terminal.
// Its age is checked after inspection, even when that inspection is slow.
type ResumeAttempt struct{ started time.Time }

func UnconfirmedResume(id string) ResumeAttempt {
	v, _ := unconfirmed.Load(id)
	attempt, _ := v.(ResumeAttempt)
	return attempt
}

func (a ResumeAttempt) Pending() bool { return time.Since(a.started) < resumeHold }

func MarkUnconfirmed(id string, started time.Time) {
	unconfirmed.Store(id, ResumeAttempt{started: started})
}

func ClearUnconfirmed(id string) { unconfirmed.Delete(id) }

// codexResumableIn says whether Resume can bring thread id back in a terminal.
func (n Driver) Resumable(ctx context.Context, id string, pass Inspection) bool {
	src, ok := n.Pool.Source(id)
	if !ok || src.Path() == "" || src.Thread() != id || pass.Ownership.Reserved(id, src.Thread()) {
		return false
	}
	if _, live := n.Rows.Agent(id); live {
		return false
	}
	if !n.Hosts.Resumable(ctx, id) {
		return false
	}
	held := n.Pool.LiveRollout(id) != ""
	if held {
		return false
	}
	if _, _, err := n.Pool.Owner(id); !errors.Is(err, codexdaemon.ErrNoOwner) {
		return false
	}
	if n.Pool.Connecting(src.Home()) { // its app-server may own the thread once it is back
		return false
	}
	if _, err := pass.Files.Resolve(src.Path()); errors.Is(err, os.ErrNotExist) {
		src = src.WithPath(codexresume.RelocatedPath(err, src.Path(), codexhistory.RolloutPathIn(src.Home(), src.Thread(), pass.History)))
	}
	o := pass.Files.Origin(src.Path())
	if codexresume.OriginBlocks(o.Exec(), o.Sub(), o.Guardian(), o.Parent()) {
		return false
	}
	// A shared app-server stamp corroborated by the sidebar remains App-owned. Only an explicit desktop origin becomes
	// eligible for terminal recovery after the App and every writer have stopped.
	if codexresume.SharedAppOwned(o.SharedStamp(), pass.App.Listed(src)) {
		return false
	}
	desktop := o.Desktop()
	if desktop {
		// Refuse resuming a Codex App thread whenever the App bus or native queue is live or the App itself is running
		// and could load it.
		if pass.App.Available(src.Home()) {
			return false
		}
		if pass.Locks != nil {
			if pass.App.Running(src.Home()) {
				return false
			}
		} else if running, complete := n.Pool.AppRunningNow(src.Home()); running || !complete {
			return false
		}
	}
	m, ok := codexhistory.MetaOfIn(src.Home(), src.Path(), pass.History)
	if !ok {
		return false
	}
	// The turn state is the session scan's (quickMeta), not the rollout header's.
	var turn Turn
	if st, err := pass.Files.Stat(src.Path()); err == nil {
		turn = n.Sessions.Turn(src.Path(), st)
	}
	if n.codexEncryptedFailed(id, turn) || desktop && codexdesktop.TurnRunning(src.Path(), turn.Open) {
		return false
	}
	return codexresume.Eligible(m.Sub, m.Cwd != "", n.OS.Held(src, pass))
}

// codexHeldNow: a Codex process has the rollout at path open right now, or the processes could not all be read. The
// list's holders come from a scan up to 30 seconds old (discoverCodex): a Codex opened on the computer since, or a
// resume still starting, would be a second writer of the thread.
func (n Driver) HeldNow(path string) bool {
	open, complete := n.OpenNow(path, false)
	return open || !complete
}

// codexOpenNow says whether a Codex process has the rollout at path open right now (cliOnly: a Codex CLI, not an
// app-server, which keeps a thread it has loaded), and whether every process could be listed and read (complete).
func (n Driver) OpenNow(path string, cliOnly bool) (open, complete bool) {
	procs, listed := n.Pool.Scan()
	if cliOnly {
		procs = slices.DeleteFunc(procs, func(p codexdiscovery.Process) bool { return p.Endpoint != "" })
	}
	rollouts, read := n.Sessions.OpenFiles(procs)
	complete = listed && read
	if codexresume.HoldsBasePath(rollouts, path) {
		return true, complete
	}
	return false, complete
}

func (n Driver) LookupPATH() string {
	loaded, shellPath := n.Commands.Lookup.CodexLookupInfo()
	return codexwrapper.CodexWrapperLookupPath(loaded, shellPath, os.Getenv("PATH"))
}

func (n Driver) CanonicalTarget() (unsafe bool, nativeBin string) {
	p := n.Commands.CanonicalBin()
	if p == "" || codexdiscovery.IsCLIExecutable(p) {
		return false, ""
	}
	return codexwrapper.AuditCanonicalCodexResumeTarget(p, n.LookupPATH(), n.Home, n.Tabs.Bundled(), codexdiscovery.IsCLIExecutable, n.Commands.WrapperProbe)
}

// codexResumeSafeArgv rewrites bare "codex" in argv to a verified native Codex binary when
// canonical PATH codex is an unsafe wrapper, preserving leading assignments and trailing args.
func (n Driver) SafeArgv(argv []string) ([]string, error) {
	return codexwrapper.CodexResumeSafeArgv(argv, n.CanonicalTarget, codexwrapper.ScriptShown(n.Commands.CanonicalBin(), n.Home))
}

// codexResumeLauncher is the launcher a thread started outside Persona is resumed with: the caller's when it runs
// Codex in this machine's own Codex home, else plain codex (or a verified native Codex target when canonical codex
// on PATH is a wrapper that overrides CODEX_HOME, sets --remote, or cannot be fully audited; "" refuses resume when none is available).
func (n Driver) ResumeLauncher(ctx context.Context, launcher string) string {
	if filepath.IsAbs(launcher) && codexdiscovery.IsCLIExecutable(launcher) {
		return launcher
	}
	var argv []string
	found := false
	if launcher != "" && launcher != "claude" {
		argv, found = n.Commands.Launcher(ctx, launcher)
	}
	fallback := func() string {
		if unsafe, nativeBin := n.CanonicalTarget(); unsafe {
			return nativeBin
		}
		return "codex"
	}
	if found {
		if codexwrapper.CodexArgvUsesUnsafeLookup(argv) {
			return fallback()
		}
		path := codexwrapper.CodexArgvCommandPath(argv)
		if path == "" && len(argv) == 1 {
			if sp := n.Commands.Lookup.ScriptPath(launcher); sp != "" && (argv[0] == sp || launcher == "codex") {
				path = sp
			}
		}
		if path != "" && path != n.Bin && !codexdiscovery.IsCLIExecutable(path) {
			p, err := n.Commands.Scripts.Read(path, n.Home)
			if err != nil || p.Agent != "codex" || p.EnvUnknown || p.Env["CODEX_HOME"] != "" || codexstart.OnRemote(p.Args) || n.Commands.Scripts.Remote(path, n.Home) ||
				!codexwrapper.CodexWrapperChainSafeForDefaultHome(path, p.Program, n.LookupPATH(), n.Home, codexdiscovery.IsCLIExecutable, n.Commands.WrapperProbe) {
				return fallback()
			}
		}
	}
	picked := codexresume.ResumeLauncher(launcher, argv, found, codexstart.OnRemote(argv))
	if picked == "codex" {
		return fallback()
	}
	if found && codexwrapper.CodexArgvInvokesBareCodex(argv) {
		if unsafe, nativeBin := n.CanonicalTarget(); unsafe && nativeBin == "" {
			return ""
		}
	}
	return picked
}

// resumeCodexThread resumes Codex thread id with text as its next message ("" for none): with what Persona started
// it with when it did, otherwise in its rollout's directory through launcher (when it runs Codex) or plain codex.
// What it was resumed with is kept, so the next time it comes back the same way.
func (n Driver) resumeCodexThread(ctx context.Context, id, launcher, text string, images []proto.Image, mode string) error {
	saved, mine := n.State.Get(id)
	st, previousMode := ResumeRecord{Launcher: saved.Launcher(), Cwd: saved.Cwd(), Mode: saved.AppMode()}, saved.AppMode()
	if mode != "" {
		st.Mode = "" // An explicit non-plan choice restores the launcher's own permission behavior.
		if codex.ModeIsReadOnly(mode) {
			st.Mode = proto.ModePlan
		}
	}
	complete := mine && st.Launcher != "" && st.Cwd != ""
	busy := sessionexec.Refusal(ResumeRefused, "这个 Codex 会话正在电脑上运行（或还在启动），这次没有发送：等它出现在列表里再发。", nil)
	if UnconfirmedResume(id).Pending() {
		return busy
	}
	if path := n.Identity.Path(id); path != "" && n.Pool != nil && n.HeldNow(path) {
		return busy
	}
	if src, ok := n.Pool.Source(id); ok && n.Now.App.Origin(src).OfApp() {
		running, complete := n.Pool.AppRunningNow(src.Home())
		if running {
			return codexdaemon.TakeoverRefusal("app_running")
		}
		if !complete {
			return codexdaemon.TakeoverRefusal("unavailable")
		}
	}
	if !complete {
		src, ok := n.Pool.Source(id)
		path := ""
		if ok {
			path = cmp.Or(n.Identity.Path(id), src.Path())
		}
		if !ok || path == "" {
			return sessionexec.Refusal(ResumeRefused, "Codex 会话请在电脑上恢复（codex resume）：找不到它的会话记录。", nil)
		}
		st.Launcher = n.ResumeLauncher(ctx, launcher)
		if st.Launcher == "" {
			return codexwrapper.CodexWrapperError(ResumeRefused, codexwrapper.CodexWrapperResume, codexwrapper.ScriptShown(n.Commands.CanonicalBin(), n.Home), "")
		}
		st.Cwd = codexhistory.MetaOf(src.Home(), path).Cwd
	}
	err := n.ResumeIO.Start(ctx, id, saved, st, text, images)
	if err != nil && codextakeover.EncryptedFailure(err.Error()) {
		n.Plans.Fail(id)
		ClearUnconfirmed(id)
		return codexdaemon.TakeoverRefusal("continue_only")
	}
	if sessionexec.MaybeDelivered(err) && n.ResumeIO.Pane(id) != "" { // a tab runs it (one never made holds nothing off)
		MarkUnconfirmed(id, time.Now())
	} else {
		ClearUnconfirmed(id)
	}
	if (!complete || st.Mode != previousMode) && (err == nil || sessionexec.MaybeDelivered(err)) {
		pane := n.ResumeIO.Pane(id)
		if a, ok := n.Rows.Agent(id); ok {
			pane = a.PaneID
		}
		n.State.ResumeCodex(id, st.Launcher, st.Cwd, st.Mode, pane)
	}
	return err
}

// resumeCodexSession is session.start's resume of a Codex thread that is not running: resumed like a message would
// resume it, without one unless the start brings its first.
func (n Driver) Resume(ctx context.Context, id, launcher, prompt, mode string) (*proto.Session, error) {
	defer n.Exec.Writes().Take(id)() // not while a message to it is resuming it too
	if a, ok := n.Rows.Agent(id); ok {
		if codex.ModeIsReadOnly(mode) {
			return nil, n.ResumeIO.ReadonlyError() // A concurrent start cannot receive new CLI permission flags.
		}
		return n.Rows.SessionRow(id, a), nil
	}
	st, mine := n.State.Get(id)
	if !n.Resumable(ctx, id, n.Now) && (n.ResumeIO.External(id) || !mine || st.Launcher() == "" || st.Cwd() == "") {
		return nil, sessionexec.Refusal(ResumeRefused, "这个 Codex 会话正被别的程序打开，或不是在终端里开的：请在电脑上恢复（codex resume）。", nil)
	}
	if err := n.resumeCodexThread(ctx, id, launcher, prompt, nil, mode); err != nil {
		return nil, err
	}
	a, ok := n.Rows.Agent(id)
	if !ok {
		return nil, sessionexec.Refusal(ResumeRefused, fmt.Sprintf("Codex 没有接上会话 %s", id), nil)
	}
	return n.Rows.SessionRow(id, a), nil
}

// A session owned outside Persona may only resume through its own server.
func (n Driver) CheckExternal(ctx context.Context, id, host string) error {
	if n.ResumeIO.External(id) && !n.Resumable(n.ResumeIO.Choose(ctx, host), id, n.Now) { // codex_resume.go
		if src, ok := n.Pool.Source(id); ok && n.Now.App.Origin(src).OfApp() {
			if running, _ := n.Pool.AppRunningNow(src.Home()); running {
				return sessionexec.Refusal("codex_read_only", i18n.T(i18n.From(ctx), "codex-takeover.app_running"), nil)
			}
		}
		return sessionexec.Refusal("codex_read_only", "外部 Codex 会话只能接入原 app-server，不能用启动器恢复", nil)
	}
	return nil
}
