package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// agentMarkEnv marks a terminal Persona opened for an Agent, and the Agent's own processes (#10111,
// docs/integrations/engines.md "Agents run in a terminal"): a shell's startup files can tell such a terminal from one
// the user opened. herdr, the Herdr App and Orca start the shell with it (startShellEnv, host.EnvLauncher); agentCommand
// puts it in front of the Agent too, for engines whose terminals take no environment (Tern, an Orca without env).
const agentMarkEnv = "PERSONA_AGENT=1"

// A tab a start opens runs the user's shell, and its startup files run before anything the node types: oh-my-zsh's
// "Would you like to update? [Y/n]" read its key while ~/.zshrc loaded, so the start waited on it and ended with
// shell_waiting (#2570), and every retry opened another tab that stopped on the same question (#10365). What the
// node types (agentenv.go) comes too late for that. So the tab's shell is given startShellEnv as it is made, where
// the engine takes an environment for a new shell (host.EnvLauncher: herdr's tab.create / workspace.create env, the
// Herdr App's terminal.run env, Orca's terminal.create env; Tern takes none yet): the Agent mark (agentMarkEnv,
// #10111) and the startup frameworks' own switches for their questions. The typed start line unsets the switches again
// (startupOnlyEnv) and keeps the mark, so the Agent and the shell the tab keeps run with the user's environment. Only
// start tabs get them: a terminal the user opens, a split, a preview's server never do.
//
// A start tab in a linked worktree is also given its worktree's dev server ports (PERSONA_PORT, PERSONA_PORT_RANGE,
// PORT: worktreePortEnv, worktree_ports.go, #23209). Those are not startup switches: the typed line keeps them, so the
// Agent and what it runs have them. Tern takes no environment for a new shell, so its Agents get none.

// startShellEnv is the environment ("KEY=VALUE") of a start tab's shell: the Agent mark, oh-my-zsh's update check and
// compfix prompt off (DISABLE_AUTO_UPDATE wins over DISABLE_UPDATE_PROMPT; DISABLE_UPDATE_PROMPT alone would update
// without asking, a git pull in the tab, so they always go together; oh-my-bash reads DISABLE_AUTO_UPDATE too) and
// powerlevel10k's configuration wizard off (it would take the typed line as answers and rewrite ~/.zshrc). Nothing that
// changes what a shell may do.
var startShellEnv = []string{
	agentMarkEnv,
	"DISABLE_AUTO_UPDATE=true",
	"DISABLE_UPDATE_PROMPT=true",
	"ZSH_DISABLE_COMPFIX=true",
	"POWERLEVEL9K_DISABLE_CONFIGURATION_WIZARD=true",
}

// startShellEnvFor returns startShellEnv plus the node's 1Password CLI guard environment (secgate.WithOpGuardEnv) for Agent tabs.
func startShellEnvFor(nodeDir string) []string {
	env := append([]string(nil), startShellEnv...)
	return append(env, secgate.OpGuardEnvList(nodeDir)...)
}

// startShellEnvAt is startShellEnvFor for a start tab whose shell opens in cwd: plus the ports of the linked worktree
// cwd is in (worktreePortEnv), and any sanitized per-task tool_env overrides in ctx, if any.
func startShellEnvAt(ctx context.Context, nodeDir, cwd string) []string {
	env := append(startShellEnvFor(nodeDir), localws.WorktreePortEnv(ctx, cwd)...)
	return append(env, proto.ToolEnvList(startflow.ToolEnv(ctx))...)
}

// CreateStartSpace is launch.CreateSpace for a start's new tab: its shell starts with startShellEnv where the engine
// takes an environment for it (host.EnvLauncher).
func createStartSpaceWithDir(ctx context.Context, launch host.Launcher, nodeDir, cwd, label string) (*host.Created, error) {
	if el, ok := launch.(host.EnvLauncher); ok {
		return el.CreateSpaceEnv(ctx, cwd, label, startShellEnvAt(ctx, nodeDir, cwd))
	}
	return launch.CreateSpace(ctx, cwd, label)
}

// CreateStartSlot is launch.CreateSlot for a start's new tab, as CreateStartSpace.
func createStartSlotWithDir(ctx context.Context, launch host.Launcher, nodeDir, space, cwd, label string) (*host.Created, error) {
	if el, ok := launch.(host.EnvLauncher); ok {
		return el.CreateSlotEnv(ctx, space, cwd, label, startShellEnvAt(ctx, nodeDir, cwd))
	}
	return launch.CreateSlot(ctx, space, cwd, label)
}
