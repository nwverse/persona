package codexterminal

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// validateCodexConfigModel fails fast when <home>/config.toml sets a non-empty `model` that is not a valid slug.
func ValidateConfigModel(home string) error {
	raw := codexmodel.ReadConfigRawModel(home)
	if raw == "" || proto.ValidModelID(raw) {
		return nil
	}
	data := map[string]string{"model": raw}
	sug := codexmodel.SuggestSlug(home, raw)
	var msg string
	if sug != "" {
		data["suggestion"] = sug
		msg = fmt.Sprintf("Codex config.toml sets invalid model %q (use slug %q instead). Fix it in Settings › Codex Settings or pick an explicit model.", raw, sug)
	} else {
		msg = fmt.Sprintf("Codex config.toml sets invalid model %q. Fix it in Settings › Codex Settings or pick an explicit model.", raw)
	}
	return sessionexec.Refusal(proto.CodeCodexInvalidConfigModel, msg, data)
}

// codexLauncher is codexArgv for a start: the node reads its launcher list first when it has not since it started
// (the app keeps the list it got across a node restart, so a start can come before any launchers.list).
func (n Commands) Launcher(ctx context.Context, launcher string) ([]string, bool) {
	if n.Discovery.Native(n.Discovery.Kind(ctx)) {
		words, ok := n.Discovery.Argv(launcher)
		if !ok && n.Discovery.AgentType(launcher, "") == "codex" {
			return []string{launcher}, true
		}
		return words, ok // Windows program starts never load POSIX rc files
	}
	if !n.Lookup.Loaded() && launcher != "claude" {
		n.Discovery.Load(ctx)
	}
	return n.Discovery.Argv(launcher)
}

// codexFunctionLauncher refuses a launcher that is a shell function running Codex (what the launcher probe found):
// from the phone a Codex starts only as plain codex or an alias running it, whose words codex-start can run without a
// shell; as a Claude it would only fail. nil for any other launcher. probe false: only what an earlier probe found
// (a probe sources ~/.zshrc, and startAsync answers at once; the start after it probes).
func (n Commands) FunctionLauncher(ctx context.Context, launcher string, probe bool) error {
	if runtime.GOOS == "windows" && n.Discovery.Kind(ctx) == host.HerdrCore {
		return nil // profile launchers run through PowerShell with literal arguments
	}
	if launcher == "claude" {
		return nil
	}
	if _, managed := n.Managed.Launcher(launcher); managed {
		return nil
	}
	if _, ok := n.Discovery.Argv(launcher); ok {
		return nil
	}
	var d proto.LauncherDetail
	if probe {
		d = n.Discovery.Probe(ctx, launcher)
	} else {
		if cached, ok := n.Cache.FreshDetail(launcher, 10*time.Minute); ok {
			d = cached
		}
	}
	if d.Error != "" {
		return fmt.Errorf("launcher %q probe did not answer; refusing to start a session: %s", launcher, d.Error)
	}
	if d.Agent == "codex" {
		return sessionexec.Refusal("codex_launcher", "启动器「"+launcher+"」是个跑 Codex 的 shell 函数：从手机新建 Codex 会话只支持 codex 本身和直接跑 codex 的 alias，换一个启动器再试。", nil)
	}
	return nil
}

// codexBypassArgv is launcher's words argv with the flag that runs Codex without approvals or sandbox, for a start in
// bypassPermissions: a managed launcher whose own arguments end in "--" gets it through Launch (codexBypassEnv).
func (n Commands) BypassArgv(launcher string, argv []string) []string {
	if managed, ok := n.Managed.Launcher(launcher); ok && len(argv) >= 3 && slices.Equal(argv[:3], []string{n.Bin, "launch", launcher}) {
		// Only this wrapper executes managed Args; a same-name shell alias takes precedence.
		args := append(slices.Clone(managed.Args), argv[3:]...)
		if len(codexstart.BypassArgs(args, codexstart.ValueFlags)) == len(args) {
			return argv
		}
		if slices.Contains(managed.Args, "--") {
			return append([]string{n.BypassEnv + "=1"}, argv...)
		}
	}
	return codexstart.BypassArgs(argv, codexstart.ValueFlags)
}

// codexExecutionArgs is a Codex launcher's words argv running model execution e: its model in place of any the words
// name, and its effort, which as the purpose's explicit choice takes precedence over the launcher's defaults.
func ExecutionArgs(argv []string, e modelswitch.Execution) []string {
	return codexstart.ExecutionArgs(argv, e.Model, e.Effort, e.ServiceTier, agentexec.WithoutModelArgs)
}

// codexScriptRemote reports whether launcher (or an absolute script path in argv) is a
// wrapper script that passes remote flags or contains an invocation that cannot be statically audited.
func (n Commands) ScriptRemote(launcher string, argv []string) bool {
	doubt, _ := n.WrapperDoubt(launcher, argv, false)
	return doubt != ""
}

func (n Commands) WrapperDoubt(launcher string, argv []string, readOnly bool) (reason, where string) {
	if _, managed := n.Managed.Launcher(launcher); managed {
		return "", ""
	}
	return codexwrapper.CodexWrapperDoubt(launcher, argv, n.Bin, n.UserHome, n.ScriptLimit, readOnly, codexdiscovery.IsCLIExecutable,
		func(p string) (bool, bool, bool, bool) { return n.Scripts.Audit(p, n.UserHome) },
		n.ScriptProgram, n.Lookup.ScriptPath(launcher), n.CanonicalBin())
}

func (n Commands) ScriptProgram(path string) (string, string, bool) {
	sp, err := n.Scripts.Read(path, n.UserHome)
	return sp.Agent, sp.Program, err == nil
}

// codexOwnEffort is e without an effort the Codex that argv starts in cwd already runs (codexEffortInherited).
func (n Commands) OwnEffort(ctx context.Context, argv, pane []string, cwd string, e modelswitch.Execution) modelswitch.Execution {
	if e.Effort != "" && n.EffortInherited(ctx, argv, pane, cwd, e.Effort) {
		e.Effort = ""
	}
	return e
}

// codexEffortInherited delegates the config/shell inheritance decision to the
// codexstart core; the node supplies its config, project walk and CLI ports.
func (n Commands) EffortInherited(ctx context.Context, argv, pane []string, cwd, effort string) bool {
	return codexstart.EffortInherited(ctx, argv, pane, cwd, effort, codexstart.EffortPorts{
		ConfigPath: func() string { return codexhome.ConfigPath(n.Home) },
		ConfigEffort: func(text string) (string, bool) {
			return codexhome.TopLevelString(text, "model_reasoning_effort")
		},
		NoProjectEffort: n.noProjectEffort,
		CodexHome:       func() string { return n.Home },
		ResolveCLI:      n.resolveEffortCLI,
		SameDir:         localpath.SameDir,
	})
}

func (n Commands) resolveEffortCLI(ctx context.Context, words, pane, assignments []string, cwd string) (string, string) {
	exe, home, _ := n.CLI.CodexStartCLI(ctx, words, pane, assignments, cwd)
	return exe, home
}

// noProjectEffort: none of the project configs Codex may read for dir names an effort or a profile. The pure
// directory walk lives in codexdiscovery; the node supplies this home so the Codex home folder is excluded.
func (n Commands) noProjectEffort(dir string) bool {
	return codexdiscovery.NoProjectEffort(dir, n.Home)
}

// Herdr refuses an apostrophe even inside quoted argv; TOML's Unicode escape preserves it.
func TaskConfig(text string) string {
	value, _ := json.Marshal(text)
	return "developer_instructions=" + strings.ReplaceAll(string(value), "'", `\u0027`)
}

func (n Commands) CanonicalBin() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	if p := n.Lookup.ScriptPath("codex"); filepath.IsAbs(p) {
		return p
	}
	loaded, hasAlias, bin := n.Lookup.CodexCanonicalInfo()
	if loaded {
		if filepath.IsAbs(bin) {
			return bin
		}
		return ""
	}
	if hasAlias {
		return ""
	}
	if lp, err := exec.LookPath("codex"); err == nil {
		return lp
	}
	return ""
}

type Discovery interface {
	Kind(context.Context) string
	Native(string) bool
	AgentType(string, string) string
	Argv(string) ([]string, bool)
	Load(context.Context)
	Probe(context.Context, string) proto.LauncherDetail
}

type Managed interface {
	Launcher(string) (proto.ManagedLauncher, bool)
}

type ShellLookup interface {
	Loaded() bool
	ScriptPath(string) string
	CodexCanonicalInfo() (bool, bool, string)
	CodexLookupInfo() (bool, string)
}

type Script = struct {
	Agent, Program string
	Args           []string
	Env            map[string]string
	EnvUnknown     bool
}

type Scripts interface {
	Read(path, home string) (Script, error)
	Audit(path, home string) (bool, bool, bool, bool)
	Remote(path, home string) bool
}

type commands struct {
	Lookup ShellLookup
	Cache  interface {
		FreshDetail(string, time.Duration) (proto.LauncherDetail, bool)
	}
	Scripts             Scripts
	BypassEnv           string
	ScriptLimit         int64
	UserHome, Home, Bin string
	Managed             Managed
	CLI                 codexdaemon.Launcher
	Discovery           Discovery
}

type Commands = commands

func (n Commands) WrapperProbe(path, home string) (string, string, map[string]string, []string, bool, bool, bool) {
	sp, err := n.Scripts.Read(path, home)
	if err != nil {
		return "", "", nil, nil, false, false, false
	}
	return sp.Agent, sp.Program, sp.Env, sp.Args, sp.EnvUnknown, codexstart.OnRemote(sp.Args) || n.Scripts.Remote(path, home), true
}

// CheckAsync rejects launchers that cannot return a thread id before
// their first turn. They have to use the synchronous first-message path.
func (n Commands) CheckAsync(ctx context.Context, launcher string) error {
	if err := n.FunctionLauncher(ctx, launcher, false); err != nil {
		return err
	}
	if _, ok := n.Launcher(ctx, launcher); ok {
		return sessionexec.Refusal("codex_needs_prompt", "新建 Codex 会话要连第一条消息一起发（更新 App 后再试）。", nil)
	}
	return nil
}
