package codexdaemon

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
)

func (n *Registry) AppRunningNow(home string) (running, complete bool) {
	if home != "" && codexdesktop.CodexDesktopAvailable(home) {
		return true, true
	}
	return n.DesktopProcessRunning(home)
}

func (n *Registry) DesktopProcessRunning(home string) (running, complete bool) {
	if n == nil {
		return false, true
	}
	procs, listed := n.Scan()
	target := canonicalCodexHome(home, n.home)
	for _, p := range procs {
		if !p.Desktop {
			continue
		}
		pHome := canonicalCodexHome(cmp.Or(p.Home, n.defaultHome()), n.home)
		if target == "" || pHome == "" || pHome == target {
			return true, listed
		}
	}
	return false, listed
}

// codexTurnRunning reports whether src's rollout currently shows an unfinished turn.
