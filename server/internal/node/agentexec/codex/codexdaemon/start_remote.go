package codexdaemon

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func (n *Registry) startEffortRemote(ctx context.Context, home, endpoint, exe string, pane []string, start Launcher) *Remote {
	home = canonicalCodexHome(home, n.home)
	if home == "" {
		return nil
	}
	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	local := endpoint == "" || endpoint == "unix://" || endpoint == "unix://"+socket
	if local {
		endpoint = "unix://" + socket
	}
	if c := n.readyStartRemote(home, endpoint); c != nil {
		return c
	}
	cfg := n.Inventory()
	if !local || n.root != "" || cfg.Discovery != nil && !*cfg.Discovery {
		return nil
	}
	if daemonNeedsStart(ctx, socket) {
		daemonDir := n.DaemonDir()
		if daemonDir == "" {
			return nil
		}
		cmd := exec.CommandContext(ctx, exe, "app-server", "daemon", "start")
		var daemonExtraEnv []string
		if runtime.GOOS != "windows" {
			// Load the launcher's shell environment, then restore the selected Codex home and the
			// 1Password CLI guard after interactive rc files run.
			shell, flag, restore, snippet := start.DaemonShell(n.dir, home)
			plan := codexstart.PlanDaemonCommand(shell, flag, codexstart.ShellRestoreEnv, snippet,
				"persona-codex-daemon", daemonDir, exe, restore)
			cmd = exec.CommandContext(ctx, plan.Program(), plan.Args()...)
			daemonExtraEnv = plan.ExtraEnv()
		}
		cmd.Dir = daemonDir
		env := append(append(cmd.Environ(), pane...), codexstart.StartMarker, "CODEX_HOME="+home)
		env = start.DaemonEnv(env, n.dir)
		cmd.Env = append(env, daemonExtraEnv...)
		cmd.WaitDelay = time.Second
		if err := cmd.Run(); err != nil {
			return nil
		}
	}
	if _, _, err := ValidateEndpoint(endpoint); err != nil {
		return nil
	}
	n.Discover()
	// The node's regular inventory loop owns this connection beyond the start.
	for ctx.Err() == nil {
		if c := n.readyStartRemote(home, endpoint); c != nil {
			return c
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}
