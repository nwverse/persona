package node

import (
	"os"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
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

	var here []codexhooks.Observation
	hooks := n.hookBook.Snapshot()
	for id, hook := range hooks {
		hookHome := firstNonEmpty(hook.Home, codexmodel.HomeOf(hook.TranscriptPath))
		if hookHome == "" && sources[id] || hookHome != "" && canonicalCodexHome(hookHome, n.home) == home {
			here = append(here, hook)
		}
	}
	return slices.ContainsFunc(here, codexhooks.Observation.Active)
}

func (n *Node) RecentRollouts(home string) ([]string, bool) {
	rollouts, ok := codexhistory.RolloutsIn(home, nil)
	paths := make([]string, 0, len(rollouts))
	for _, s := range rollouts {
		paths = append(paths, s.Path)
	}
	return paths, ok
}
func (n *Node) OpenRolloutTurn(path string, st os.FileInfo) bool {
	m := n.metadata().Read(path, st)
	return m.Tail().TurnOpen && !m.Tail().TurnClosed
}
func (n *Node) OpenFiles(processes []codexdiscovery.Process) (map[int][]string, bool) {
	return scanOpenRollouts(processes)
}
func (n *Node) DaemonCLI() string { return codexAppCLIOnDisk() }
