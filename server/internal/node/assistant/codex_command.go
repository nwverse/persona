// Codex app-server command construction. The node root owns its launcher
// registry and shell flag lookup; this package assembles the launch command
// and environment behind a narrow port.
package assistant

import (
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexCommandDeps is the node state the Codex assistant command builder needs.
type CodexCommandDeps interface {
	NodeDir() string
	LauncherForScript(name string) string
	ManagedLauncher(name string) (proto.ManagedLauncher, bool)
	CodexCatalog(l proto.ManagedLauncher) string
	ManagedEnv(l proto.ManagedLauncher) []string
	LaunchArgv(provider proto.ManagedLauncher, args []string, model string, env []string, catalog string) []string
	ShellFlag(shell string) string
	AppServerScript(launcher string) string
}

// CodexAssistantCommand is the command that runs the Codex assistant's
// app-server with launcher in shell.
func CodexAssistantCommand(d CodexCommandDeps, shell, launcher string, args []string, resume bool) *exec.Cmd {
	baseEnv := modelswitch.WithoutEnv(os.Environ(), []string{CategoriesEnv, nodeclient.CategoriesFileEnv})
	env := identity.Environment(baseEnv, "PERSONA_ASSISTANT=1")
	if runtime.GOOS == "windows" {
		command := d.LauncherForScript(launcher) + " app-server"
		routeCodex := launcher == "codex"
		if provider, ok := d.ManagedLauncher(launcher); ok && provider.AgentType() == "codex" {
			catalog := d.CodexCatalog(provider)
			managed := d.ManagedEnv(provider)
			model := provider.Model
			if model == "" && !resume && NeedsManagedCodexCatalogModel(provider, managed) {
				model = PickManagedCodexCatalogModel(provider.Models)
			}
			prefix := d.LaunchArgv(provider, args, model, managed, catalog)
			args = append(prefix[1:], "app-server")
			env = identity.Environment(modelswitch.WithoutEnv(env, modelswitch.EnvClearFor(provider)), managed...)
			command, routeCodex = "& 'codex'", true
			env = append(env, hostproc.PowerShellManagedEnvironment(managed))
		}
		prelude := codexstart.PowerShellAssistantPathPrelude
		if routeCodex {
			prelude = codexstart.PowerShellCodexPrelude
		}
		line := prelude + command + hostproc.LocalShellArgs(args)
		cmd := exec.Command(shell, "-NoLogo", "-NonInteractive", "-Command", hostproc.PowerShellProcessScript(line))
		cmd.Env = secgate.WithOpGuardEnv(env, d.NodeDir())
		return cmd
	}
	var script string
	if provider, ok := d.ManagedLauncher(launcher); ok && provider.AgentType() == "codex" {
		catalog := d.CodexCatalog(provider)
		managed := d.ManagedEnv(provider)
		model := provider.Model
		if model == "" && !resume && NeedsManagedCodexCatalogModel(provider, managed) {
			model = PickManagedCodexCatalogModel(provider.Models)
		}
		prefix := d.LaunchArgv(provider, args, model, managed, catalog)
		// Keep the assistant's process and provider flags before app-server. Running
		// personad launch here bypasses the shell's codex wrapper and starts a TUI.
		args = append(prefix[1:], "app-server")
		script = codexstart.AssistantPathPrelude + `if [[ -n "${PERSONA_MODEL_SOURCE_BIN-}" && -n "${PERSONA_MODEL_SOURCE_HOSTS-}" ]]; then "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@"; else builtin command codex "$@"; fi`
		env = identity.Environment(modelswitch.WithoutEnv(env, modelswitch.EnvClearFor(provider)), managed...)
		var proxies []string
		for _, assignment := range managed {
			key, _, _ := strings.Cut(assignment, "=")
			if len(modelswitch.OtherSpelling(key)) > 0 {
				proxies = append(proxies, assignment)
			}
		}
		if len(proxies) > 0 {
			// The interactive shell can export a proxy or bypass list of its own. Restore the managed values after its rc files.
			carriers, extraEnv := codexstart.ShellEnvCarriers(proxies)
			env = append(env, extraEnv...)
			args = append(carriers, args...)
			script = codexstart.ShellRestoreEnv + script
		}
	} else {
		script = d.AppServerScript(launcher)
	}

	cmd := exec.Command(shell, append([]string{d.ShellFlag(shell), script, "persona"}, args...)...)
	cmd.Env = secgate.WithOpGuardEnv(env, d.NodeDir())
	return cmd
}
