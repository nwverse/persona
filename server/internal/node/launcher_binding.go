package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"os"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/nodeclient"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexArgv is how a Codex launcher runs: plain codex, or an alias's words; ok false when the launcher is not Codex's.
func (n *Node) codexArgv(launcher string) ([]string, bool) {
	words, ok := mprobe.DefaultDiscovery.CodexArgv(launcher)
	if ok {
		return words, true
	}
	if m, ok := n.managed.Launcher(launcher); ok && m.AgentType() == "codex" {
		return []string{n.bin, "launch", launcher}, true
	}
	if launcher == "codex" {
		return []string{"codex"}, true
	}
	return nil, false
}

func codexLoginShell() codexstart.LoginShell {
	return codexstart.NewLoginShell(codexStartShellProgram(), shellFlag, secgate.OpGuardShellRestorePathSnippet)
}

// CodexStartCLI resolves the native executable, home and config override under the same rc files as codex-start.
// Opaque wrappers can change provider, home or permissions before invoking the CLI.
func (n *Node) CodexStartCLI(ctx context.Context, words, pane, assignments []string, cwd string) (string, string, string) {
	return codexstart.ResolveCLI(ctx, words, pane, assignments, cwd, codexstart.CLIResolvePorts{
		LookPath:       exec.LookPath,
		StartProgram:   codexstart.StartProgram,
		IsCLI:          codexdiscovery.IsCLIExecutable,
		ShellProgram:   codexStartShellProgram,
		ShellFlag:      shellFlag,
		Command:        exec.CommandContext,
		OneShot:        oneShot,
		CodexHome:      n.codexHome,
		Marker:         codexstart.StartMarker,
		ResolveTimeout: 2 * time.Second,
	})
}

// codexPaneEnv is what a pane of launch's engine holds before its shell reads the rc files, which may choose another
// codex by it: herdr's pane variables and the HERDR_AGENT codex-start runs with.
func codexPaneEnv(launch host.Launcher) []string {
	if _, ok := launch.(*herdrHost); !ok {
		return nil
	}
	return []string{"HERDR_ENV=1", "TERM_PROGRAM=herdr", classic.HerdrAgentEnv + "=" + classic.HerdrAgentFor(launch, "codex")}
}

func (*Node) DaemonShell(dir, home string) (string, string, []string, string) {
	restore := []string{"CODEX_HOME=" + home}
	if secgate.OpGuardActive(dir) {
		restore = append(restore, secgate.OpGuardEnvList(dir)...)
		restore = append(restore, secgate.OpGuardBinCarrierEnv+"="+secgate.OpGuardBinDir(dir))
	}
	shell := codexStartShellProgram()
	return shell, shellFlag(shell), restore, secgate.OpGuardShellRestorePathSnippet
}

func (*Node) DaemonEnv(env []string, dir string) []string { return secgate.WithOpGuardEnv(env, dir) }

type LocalCLI struct{}

func (LocalCLI) Restore(args []string) (codexstart.StartFile, error) { return herdrCodexRestore(args) }
func (LocalCLI) Shell() codexstart.LoginShell                        { return codexLoginShell() }
func (LocalCLI) AgentEnv() string                                    { return classic.HerdrAgentEnv }
func (LocalCLI) NativeExecutable(name string) string                 { return herdrCoreNativeExecutable(name) }
func (LocalCLI) Fallback(path string, argv []string) ([]string, error) {
	return herdrCoreFallbackArgv(path, argv)
}

func (LocalCLI) Sandbox(argv, run, env []string) ([]string, []string, sandbox.AgentStatus) {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	inner := func() *sandbox.StatusReason { return secgate.CodexInnerReason(argv, env, cwd, home) }
	return secgate.WrapAgent("codex-start", home, identity.DataDir(home), cwd, nil, inner, run, env,
		func(format string, a ...any) { codexstart.StartNotef(os.Stderr, format, a...) })
}

type launchDiscovery struct{ n *Node }

func (p launchDiscovery) Kind(ctx context.Context) string    { return p.n.StartKind(ctx) }
func (p launchDiscovery) Native(kind string) bool            { return nativeHerdrCoreHost(kind) }
func (p launchDiscovery) AgentType(name, hint string) string { return p.n.startAgentType(name, hint) }
func (p launchDiscovery) Argv(name string) ([]string, bool)  { return p.n.codexArgv(name) }
func (p launchDiscovery) Load(ctx context.Context)           { _, _ = p.n.launchers(ctx) }
func (p launchDiscovery) Probe(ctx context.Context, name string) proto.LauncherDetail {
	d, _ := p.n.launcherConfig().ProbeCached(ctx, name, p.n.keptProbe)
	return d
}

func (n *Node) codexCommands() codexterminal.Commands {
	return codexterminal.Commands{Lookup: mprobe.DefaultDiscovery, Cache: mprobe.DefaultLauncherCache, Scripts: launcherScripts{}, ScriptLimit: launchers.ScriptMaxSize, BypassEnv: launchers.CodexBypassEnv, UserHome: n.home, Home: n.codexHome(), Bin: n.bin, Managed: &n.managed, CLI: n, Discovery: launchDiscovery{n}}
}

func (LocalCLI) Guard(l *codexstart.Launch) {
	if dir := nodeclient.DataDir(); secgate.OpGuardActive(dir) {
		l.Guard(func(env []string) []string { return secgate.WithOpGuardEnv(env, dir) },
			append(secgate.OpGuardEnvList(dir), secgate.OpGuardBinCarrierEnv+"="+secgate.OpGuardBinDir(dir))...)
	}
}
func (LocalCLI) HookVar(env []string) string {
	if launchhook.Configured(env) {
		return launchhook.EnvVar
	}
	return ""
}

func (LocalCLI) Hook(ctx context.Context, exe string, argv, env []string) (string, []string, []string, bool, error) {
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	return launchhook.Apply(ctx, "codex-start", "codex", "", exe, argv, env, cwd, home, identity.DataDir(home))
}

type launcherScripts struct{}

func (launcherScripts) Read(path, home string) (codexterminal.Script, error) {
	s, err := launchers.ScriptProbeIn(path, home, nil)
	return codexterminal.Script{Agent: s.Agent, Program: s.Program, Args: s.Args, Env: s.Env, EnvUnknown: s.EnvUnknown}, err
}
func (launcherScripts) Audit(path, home string) (bool, bool, bool, bool) {
	return launchers.CodexScriptStaticAudit(path, home)
}
func (launcherScripts) Remote(path, home string) bool {
	return launchers.CodexScriptHasRemote(path, home)
}
