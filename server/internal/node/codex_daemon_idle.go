package node

import (
	"maps"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/osproc"
)

// CodexHookTurnIn: a hook reported a turn in home that has not ended. A hook that names no home is
// its session's, by the sessions registered at this moment.
func (n *Node) CodexHookTurnIn(home string) bool {
	sources := map[string]bool{}

	for id, src := range n.codexPool.Sources() {
		if src.Home() == home {
			sources[id] = true
		}
	}

	var here []codexHookState
	n.mu.Lock()
	hooks := maps.Clone(n.codexHooks)
	n.mu.Unlock()
	for id, hook := range hooks {
		hookHome := firstNonEmpty(hook.Home, codexHomeOf(hook.TranscriptPath))
		if hookHome == "" && sources[id] || hookHome != "" && canonicalCodexHome(hookHome, n.home) == home {
			here = append(here, hook)
		}
	}
	return slices.ContainsFunc(here, codexHookState.activeTurn)
}

func (hook codexHookState) activeTurn() bool {
	return codexdaemon.NewHookState(hook.status, hook.Event, hook.subagent, hook.At, hook.ParentPID).
		Active(time.Now(), codexFreshWorking, osproc.AliveMine)
}

func (n *Node) RecentRollouts(home string) ([]string, bool) {
	rollouts, ok := rolloutsIn(home, nil)
	paths := make([]string, 0, len(rollouts))
	for _, s := range rollouts {
		paths = append(paths, s.path)
	}
	return paths, ok
}
func (n *Node) OpenRolloutTurn(path string, st os.FileInfo) bool {
	m := n.meta(path, st)
	return m.turnOpen && !m.turnClosed
}
func (n *Node) OpenFiles(processes []codexdiscovery.Process) (map[int][]string, bool) {
	return scanOpenRollouts(processes)
}
func (n *Node) DaemonCLI() string { return codexAppCLIOnDisk() }
