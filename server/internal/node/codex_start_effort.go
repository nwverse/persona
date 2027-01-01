package node

import (
	"context"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/secgate"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
)

// codexOwnEffort is e without an effort the Codex that argv starts in cwd already runs (codexEffortInherited).
func (n *Node) codexOwnEffort(ctx context.Context, argv, pane []string, cwd string, e modelExecution) modelExecution {
	if e.Effort != "" && n.codexEffortInherited(ctx, argv, pane, cwd, e.Effort) {
		e.Effort = ""
	}
	return e
}

// codexEffortInherited delegates the config/shell inheritance decision to the
// codexstart core; the node supplies its config, project walk and CLI ports.
func (n *Node) codexEffortInherited(ctx context.Context, argv, pane []string, cwd, effort string) bool {
	return codexstart.EffortInherited(ctx, argv, pane, cwd, effort, codexstart.EffortPorts{
		ConfigPath: func() string { return codexhome.ConfigPath(n.codexHome()) },
		ConfigEffort: func(text string) (string, bool) {
			return codexhome.TopLevelString(text, "model_reasoning_effort")
		},
		NoProjectEffort: n.noProjectEffort,
		CodexHome:       n.codexHome,
		ResolveCLI:      n.resolveEffortCLI,
		SameDir:         sameDir,
	})
}

func (n *Node) resolveEffortCLI(ctx context.Context, words, pane, assignments []string, cwd string) (string, string) {
	exe, home, _ := n.CodexStartCLI(ctx, words, pane, assignments, cwd)
	return exe, home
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
		Marker:         codexStartMarker,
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

// noProjectEffort: none of the project configs Codex may read for dir names an effort or a profile. The pure
// directory walk lives in codexdiscovery; the node supplies this home so the Codex home folder is excluded.
func (n *Node) noProjectEffort(dir string) bool {
	return codexdiscovery.NoProjectEffort(dir, n.codexHome())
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
