package codexterminal

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/transcript"
)

// codexModelArgsMinVersion is the first Codex whose /model takes the choice as arguments instead of opening its picker.
var ModelArgsMinVersion = [3]int{0, 169, 0}

var (
	// codexSettingsWait bounds how long the rollout has to record a typed /model; codexSettingsLook is the pause between
	// two looks at the rollout and the screen. Tests shorten both.
	SettingsWait = 15 * time.Second
	SettingsLook = 250 * time.Millisecond
	// codexStartingRetry is the wait before the one retry a Codex that says it is still starting gets.
	StartingRetry = 2 * time.Second
)

// codexTerminal is a Codex on the terminal route whose /model takes arguments: the pane to type into, its rollout (where
// Codex records the change) and the Codex home the rollout is in (its models_cache.json says the efforts of each model).
type terminalView struct {
	Pane, Rollout, Home string
}

type Terminal = terminalView

type terminalSettings struct {
	Model, Effort, Tier string
}

type TerminalSettings = terminalSettings

// codexOnTerminal says whether session id is a live Codex on the terminal route: in a pane that takes keys (botmux's
// takes whole messages), not joined on an app-server (codex_effort.go drives that one), not a subagent (its parent drives
// it). Then t is where to type /model, or why is the coded refusal of a session whose change could not be made or
// confirmed that way: the running Codex is older than 0.169 (falling back to the rollout's cli_version when the running
// process cannot be read), or it has no rollout yet.
func (n Modes) OnTerminal(id string) (t Terminal, why error, ok bool) {
	return n.OnTerminalCtx(context.Background(), id, false)
}

func (n Modes) OnTerminalCtx(ctx context.Context, id string, fresh bool) (t Terminal, why error, ok bool) {
	a, live := n.Panes.View().AgentOK(id)
	if !live || a.Agent != "codex" || a.PaneID == "" || host.ParsePane(a.PaneID).Kind == host.Botmux {
		return Terminal{}, nil, false
	}
	_, thread, err := n.Pool.Owner(id)
	switch {
	case err == nil && (thread.Joined() || thread.Parent() != ""):
		return Terminal{}, nil, false // driven through its app-server, or a subagent
	case err != nil && !errors.Is(err, codexdaemon.ErrNoOwner):
		return Terminal{}, nil, false // which session this is, or what runs it, is in doubt
	}
	path := n.Path(id)
	if path == "" {
		return Terminal{}, sessionexec.Refusal(proto.CodeModesCodexNoRollout, i18n.T(i18n.Default, "rpc-errors.modes_codex_no_rollout"), nil), true
	}
	if !termhost.VersionAtLeast(n.codexTerminalVersion(ctx, a, path, fresh), ModelArgsMinVersion) {
		return Terminal{}, sessionexec.Refusal(proto.CodeModesCodexVersion, i18n.T(i18n.Default, "rpc-errors.modes_codex_version"), nil), true
	}
	return Terminal{Pane: a.PaneID, Rollout: path, Home: codexmodel.HomeOf(path)}, nil, true
}

// codexTerminalRow projects the current settings and the choices supported by the terminal thread's model.
func (n Modes) TerminalRow(id string, s *proto.Session, m ModeFacts) {
	t, why, ok := n.OnTerminal(id)
	if !ok || why != nil || s.Capabilities == nil {
		return
	}
	s.Capabilities.Model = proto.Bool(true)
	settings := n.TerminalSettingsOf(id, t, m)
	s.Model, s.Effort, s.ServiceTier = cmp.Or(settings.Model, s.Model), settings.Effort, settings.Tier
	s.Efforts = codex.EffortLevels
	if e, listed := ModelEffortsIn(t.Home, s.Model); listed {
		s.Efforts = e.Levels
		if n.Meta.SpeedAvailable(s) {
			s.ServiceTiers = codex.SpeedChoices(e.Tiers)
		}
	}
	if len(s.Efforts) == 0 {
		s.Effort = ""
	}
}

// codexTerminalSettingsOf uses native settings as soon as the rollout records a model. A rollout with only startup
// metadata has no turn settings yet, so read the launcher's options in the home identified by that rollout.
func (n Modes) TerminalSettingsOf(id string, t Terminal, m ModeFacts) TerminalSettings {
	settings := TerminalSettings{Model: m.Model, Effort: m.Effort, Tier: codex.TierID(m.ServiceTier)}
	if m.Speed.Model != "" && !m.Speed.At.Before(m.ModelAt) {
		settings.Model = m.Speed.Model
	}
	if m.Speed.Tier != "" && m.Speed.At.After(m.ServiceTierAt) {
		settings.Tier = m.Speed.Tier
	}
	if settings.Model != "" {
		return settings
	}
	st, _ := n.State.Get(id)
	settings.Tier = cmp.Or(settings.Tier, st.CodexStartTier())
	a, _ := n.Rows.Agent(id)
	argv := a.ForegroundArgv
	var launcherModel string
	if len(argv) == 0 || n.Edits.Program(argv[0]) != "codex" {
		if launcher, ok := n.Managed.Launcher(st.Launcher()); ok && launcher.AgentType() == "codex" {
			argv = append([]string{"codex"}, launcher.Args...)
			launcherModel = launcher.Model
		} else {
			argv, _ = n.Discovery.Argv(st.Launcher())
			for len(argv) > 0 && shellcmd.AssignRe.MatchString(argv[0]) {
				argv = argv[1:]
			}
		}
	}
	settings.Model = cmp.Or(st.Model(), modelswitch.ModelArg(argv), launcherModel)
	settings.Effort = cmp.Or(settings.Effort, st.ModelEffort())
	if t.Home == "" {
		return settings
	}
	cfg, err := modelhttp.CodexConfig(argv, []string{"CODEX_HOME=" + t.Home}, cmp.Or(st.Cwd(), a.Cwd, m.Start), n.UserHome)
	if err != nil {
		return settings
	}
	model, _ := cfg["model"].(string)
	effort, _ := cfg["model_reasoning_effort"].(string)
	tier, _ := cfg["service_tier"].(string)
	settings.Model = cmp.Or(settings.Model, model)
	settings.Effort = cmp.Or(settings.Effort, effort)
	settings.Tier = codex.TierID(cmp.Or(settings.Tier, tier, "default"))
	if settings.Model == "" {
		for _, entry := range codexmodel.ReadHomeModels(t.Home) {
			if entry.Default {
				settings.Model = entry.ID
				break
			}
		}
	}
	if settings.Effort == "" {
		if entry, listed := ModelEffortsIn(t.Home, settings.Model); listed {
			settings.Effort = entry.Def
		}
	}
	return settings
}

// setCodexTerminalSettings switches the Codex in t to model and / or effort ("" leaves one as it is) by typing Codex's
// own /model into its box.
func (n Modes) SetTerminalSettings(ctx context.Context, id string, t Terminal, model, effort string) (bool, error) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return false, nil
	}
	if model != "" && !proto.ValidModelID(model) {
		return false, fmt.Errorf("invalid model %q", model)
	}
	n.Meta.Forget(id) // a change made at the computer a moment ago counts
	now := n.TerminalSettingsOf(id, t, n.Meta.Read(id))
	target, listed := ModelEffortsIn(t.Home, cmp.Or(model, now.Model))
	effort, err := codex.EffortsOf(target).TerminalEffort(listed, effort, now.Effort)
	if err != nil {
		return false, err
	}
	if (model == "" || model == now.Model) && (effort == "" || effort == now.Effort) {
		return false, nil // what it runs with already
	}
	cmd, err := ModelArgsCommand(model, effort)
	if err != nil {
		return false, err
	}
	return n.ApplyTerminalSettings(ctx, id, t, cmd, TerminalSettings{Model: model, Effort: effort})
}

// applyCodexTerminalSettings retries only Codex's explicit temporary startup refusal.
func (n Modes) ApplyTerminalSettings(ctx context.Context, id string, t Terminal, cmd string, target TerminalSettings) (bool, error) {
	for try := 0; ; try++ {
		err := n.typeCodexSettings(ctx, id, t, cmd, target)
		var starting codexStarting
		if !errors.As(err, &starting) {
			if err == nil {
				// The picker reads requested_model. Publish the pick only after Codex has
				// confirmed it, before the session notification can expose the old launch ID.
				if target.Model != "" {
					n.Meta.NoteModel(id, target.Model, "")
				}
				n.Meta.Forget(id) // the row shows what Codex just recorded, not a read from before it
				n.Rows.Changed()
				return true, nil
			}
			return false, err
		}
		if try > 0 {
			return false, sessionexec.Refusal(proto.CodeModesCodexRefused, starting.Words, nil)
		}
		select { // nothing was applied: typed once more after a moment
		case <-ctx.Done():
			return false, sessionexec.Refusal(proto.CodeModesCodexRefused, starting.Words, nil)
		case <-time.After(StartingRetry):
		}
	}
}

// typeCodexSettings types cmd into the Codex in t after the checks a message gets, then waits for the outcome: nil once
// the rollout records the requested settings, Codex's refusal once the screen shows one, else,
// after codexSettingsWait, the unconfirmed error. Model and effort changes take the input lock only while typing.
// Speed changes hold it in setSessionSpeed until confirmation.
func (n Modes) typeCodexSettings(ctx context.Context, id string, t Terminal, cmd string, target TerminalSettings) error {
	unlock := func() {}
	if target.Tier == "" {
		unlock = n.Exec.Writes().Take(id)
	}
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	if err := n.Composer.Ready(ctx, t.Pane, true); err != nil {
		return err // a draft in the box, a dialog on the screen, the agent gone: nothing typed
	}
	before, _ := n.IO.ReadPane(ctx, t.Pane, "visible", 60)
	var from int64 // where the rollout ends now: only what Codex writes after it is this command's record
	if st, err := os.Stat(t.Rollout); err == nil {
		from = st.Size()
	}
	if err := n.Edits.Prompt(ctx, t.Pane, cmd); err != nil {
		if r := n.Edits.DeliveryRefusal(err); r != nil {
			return r
		}
		return sessionexec.Uncertain(err)
	}
	if err := n.Composer.Submitted(ctx, t.Pane); err != nil {
		return err // the command may still be in the box: never typed again
	}
	n.Exec.Input().Typed(t.Pane, cmd)
	release() // typed: a message may follow now
	for deadline := time.Now().Add(SettingsWait); ; {
		if SettingsRecorded(t.Rollout, from, target) {
			return nil
		}
		if after, err := n.IO.ReadPane(ctx, t.Pane, "visible", 60); err == nil {
			if err := TerminalOutcome(before, after, target); err != nil {
				if SettingsRecorded(t.Rollout, from, target) {
					return nil // recorded meanwhile: the record, not a line on the screen, says the change took
				}
				return err
			}
		}
		if !time.Now().Before(deadline) {
			return codexSettingsUnconfirmed()
		}
		select {
		case <-ctx.Done():
			return codexSettingsUnconfirmed()
		case <-time.After(SettingsLook):
		}
	}
}

// codexModelArgsCommand is the /model line that switches a Codex to model and / or effort ("" leaves either out): a
// model id held to the rule every model is (proto.ValidModelID: one word, no leading dash) and a level that is one
// lower-case word (whether the model takes it is checked before, TerminalEffort). Both empty is no command: a bare
// /model opens Codex's picker.
func ModelArgsCommand(model, effort string) (string, error) {
	return codexmodel.ModelArgsCommand(model, effort)
}

// codexStarting is Codex's answer to a /model typed while its session is still starting: tried once more.
type codexStarting = codexmodel.StartingError

// codexTerminalOutcome is Codex's refusal of the /model typed between the screens before and after: a new line of
// after that starts with Codex's words that the model or level typed is unavailable, that the command takes no
// arguments now (Codex's Reserve) or an argument it does not know, that /model waits for the running task, or that the
// session is still starting (codexStarting). Its words are Codex's (Codex 0.169 to 0.171). nil when none shows: the
// rollout says whether the change took.
//
// A line is new when after has more copies of it than before: Codex prints the same refusal again for the same pick,
// below the first one still on the screen. The words count only at the start of a line, so a tool's output or the
// agent's text that quotes them is not taken for Codex's answer.
func TerminalOutcome(before, after string, target TerminalSettings) error {
	out := codexmodel.ClassifyOutcome(before, after, codexmodel.TerminalSettings{
		Model: target.Model, Effort: target.Effort, Tier: target.Tier,
	})
	switch out.Kind {
	case codexmodel.OutcomeStarting:
		return codexStarting{Words: out.Words}
	case codexmodel.OutcomeRefused:
		return sessionexec.Refusal(proto.CodeModesCodexRefused, out.Words, nil)
	}
	return nil
}

// codexSettingsRecorded says whether the rollout at path has, past offset from, Codex's record of the requested
// settings (empty fields are ignored): the thread_settings_applied it writes as soon as it applies a /model, and
// again when a turn starts. The bounded scan lives in termhost.CodexSettingsRecorded.
func SettingsRecorded(path string, from int64, target TerminalSettings) bool {
	return termhost.CodexSettingsRecorded(path, from, target.Model, target.Effort, target.Tier)
}

// codexSettingsUnconfirmed is the answer when the command went in and the rollout did not show the change in time: it
// may yet take, so it is not called a failure, and nothing is typed again.
func codexSettingsUnconfirmed() error {
	data, _ := json.Marshal(map[string]string{"delivered": sessionexec.DeliveredUnknown})
	return &rpc.Error{Code: proto.CodeModesCodexUnconfirmed, Message: i18n.T(i18n.Default, "rpc-errors.modes_codex_unconfirmed"), Data: data}
}

// codexPanePID caches the running Codex PID found for a terminal pane between session-list passes while the same
// process keeps running (procinfo.StartMark).
type panePID struct {
	PID     int
	Start   string
	Checked time.Time
}

type PanePID = panePID

var (
	// codexBinaryVersionTimeout bounds one `<exe> --version` for a pane's running Codex.
	BinaryVersionTimeout = 2 * time.Second
	// codexBinaryVersionRetry: after `<exe> --version` fails or outputs no version, do not rerun on every list tick
	// until this passes (or the binary's mtime, size, or file identity changes).
	BinaryVersionRetry = time.Minute
	// codexPanePIDTTL bounds how long a live Codex pane's PID is reused between list passes while its start mark holds.
	codexPanePIDTTL   = 15 * time.Second
	codexPanePIDRetry = 5 * time.Second

	// Test hooks for resolving a pane process's executable and reading its `--version`.
	ProcessExecPath = func(pid int) string {
		p, err := osproc.ProcessExecPath(pid)
		if err != nil || !filepath.IsAbs(p) {
			return ""
		}
		return p
	}

	RunVersion = runCodexBinaryVersion
)

func runCodexBinaryVersion(ctx context.Context, exe string) ([]byte, error) {
	run, cancel := context.WithTimeout(ctx, BinaryVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(run, exe, "--version")
	cmd.WaitDelay = time.Second // a wrapper's child holding stdout open does not stall past the timeout
	return cmd.Output()
}

// codexTerminalVersion is the Codex version running in pane a (from its executable's `--version`, cached by path and
// mtime), falling back to the rollout's first session_meta cli_version when the pane process cannot be read (#13290).
func (n Modes) codexTerminalVersion(ctx context.Context, a host.Agent, rollout string, fresh bool) string {
	if exe := n.codexPaneExecutable(ctx, a, fresh); exe != "" {
		if v := BinaryVersion(ctx, exe); v != "" {
			return v
		}
	}
	return codexSessionVersion(rollout)
}

// codexPaneExecutable finds the executable path of the Codex running in pane a, "" when the process cannot be read
// (another user, a remote pane, or a host without process info).
func (n Modes) codexPaneExecutable(ctx context.Context, a host.Agent, fresh bool) string {
	if a.ForegroundPID > 0 {
		if _, exe := n.codexExecutableOfPIDs([]int{a.ForegroundPID}); exe != "" {
			return exe
		}
	}
	if !fresh {
		cached, ok := n.Processes.Lookup(a.PaneID)
		if ok {
			if cached.PID > 0 && cached.Start != "" && time.Since(cached.Checked) < codexPanePIDTTL && procinfo.StartMark(cached.PID) == cached.Start {
				if _, exe := n.codexExecutableOfPIDs([]int{cached.PID}); exe != "" {
					return exe
				}
			}
			if cached.PID == 0 && time.Since(cached.Checked) < codexPanePIDRetry {
				return ""
			}
		}
	}
	var pid int
	var exe string
	if n.HasHost {
		lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		pids, err := n.Edits.PaneProcesses(lookupCtx, a.PaneID)
		cancel()
		if err == nil {
			pid, exe = n.codexExecutableOfPIDs(pids)
		}
	}
	if exe == "" && n.Pool != nil {
		rpid, _ := n.Pool.PaneProcess(a.PaneID)
		if rpid > 0 {
			pid, exe = n.codexExecutableOfPIDs([]int{rpid})
		}
	}
	if ctx.Err() == nil {
		var start string
		if pid > 0 {
			start = procinfo.StartMark(pid)
		}
		n.Processes.Remember(a.PaneID, PanePID{PID: pid, Start: start, Checked: time.Now()})
	}
	return exe
}

// codexExecutableOfPIDs picks the running Codex executable from a pane's foreground PIDs. The pure
// selection lives in codexdiscovery; the node test hooks feed the process readers at call time.
func (n Modes) codexExecutableOfPIDs(pids []int) (int, string) {
	return codexdiscovery.ExecutableOfPIDs(pids, ProcessExecPath, n.Edits.ProcessArgv)
}

// codexBinaryVersion returns the version reported by `<exe> --version`, cached by executable path and modification time
// (along with size and file identity so in-place writes, atomic replacements, and repointed symlinks all invalidate).
// The cache core lives in codexdiscovery; the node runner and retry window stay as the test seams below.
func BinaryVersion(ctx context.Context, exe string) string {
	return codexdiscovery.BinaryVersions.Version(ctx, exe, RunVersion, BinaryVersionRetry)
}

// codexSessionVersions caches the Codex version each rollout's session_meta names (codexRolloutVersion): it never
// changes, and serves as fallback when the pane process's executable cannot be read. The cache core lives in
// codexdiscovery; the node keeps the rollout-meta reader.
var codexSessionVersions = codexdiscovery.NewSessionVersionCache()

// codexSessionVersion is the Codex version that started the session whose rollout is path, "" when it names none.
func codexSessionVersion(path string) string {
	return codexSessionVersions.Version(path, RolloutVersion)
}

// codexHomeEfforts caches what each Codex home's models_cache.json says about its models' efforts, read again when the
// file changes: the session list asks on every refresh of a terminal-route Codex row. The generic file cache lives in
// codexmodel; the node keeps the root model record type and its parser.
var codexHomeEfforts = codexmodel.NewHomeFileCache[agentexec.CodexModelEfforts]()

// codexModelEffortsIn is what home's models_cache.json says about model's efforts (hidden models too); listed is false
// when it names no such model, or home has no cache to read.
func ModelEffortsIn(home, model string) (e agentexec.CodexModelEfforts, listed bool) {
	return codexHomeEfforts.Lookup(codexmodel.ModelsCachePath(home), home, model, func(home string) map[string]agentexec.CodexModelEfforts {
		models, _ := codexdesktop.ReadHomeModelEfforts(home)
		return models
	})
}

type modeFacts struct {
	Model, Effort, ServiceTier, Start string
	ModelAt, ServiceTierAt            time.Time
	Speed                             transcript.SpeedObservation
}

type ModeFacts = modeFacts

type ModeStore interface {
	Forget(string)
	Read(string) ModeFacts
	NoteModel(string, string, string)
	SpeedAvailable(*proto.Session) bool
}

type TerminalOps interface {
	ProcessArgv(int) ([]string, error)
	Prompt(context.Context, string, string) error
	DeliveryRefusal(error) error
	PaneProcesses(context.Context, string) ([]int, error)
	Program(string) string
}

type modes struct {
	Discovery Discovery
	Identity
	codexdialog.Composer
	Rows     Rows
	Panes    *panes.PaneBook
	Exec     *sessionexec.Directory
	Managed  Managed
	UserHome string
	HasHost  bool
	Meta     ModeStore
	Edits    TerminalOps
}

type Modes = modes
