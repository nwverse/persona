package agymodels

import (
	"context"
	"os/exec"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/osproc"
)

// loginShellCmd builds the command a launcher script runs in, matching the node's login-shell behavior. The shell
// program and flag are resolved by the root for POSIX; Windows always uses the verified PowerShell 7 selection.
func loginShellCmd(ctx context.Context, facts Facts, script string, armGroup bool) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		shell, err := osproc.PersonaPowerShell()
		cmd = exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-Command", hostproc.PowerShellProcessScript(script))
		if err != nil {
			cmd.Err = err
		}
	} else {
		cmd = exec.CommandContext(ctx, facts.shell, facts.shellFlag, script)
		cmd.Stdin = nil
	}
	if armGroup {
		armProcessGroup(cmd)
	}
	return cmd
}
