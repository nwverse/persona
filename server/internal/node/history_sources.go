package node

import (
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/nodekit"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
)

func (n *Node) codexHome() string {
	if n.sessionScope != nil {
		return n.sessionScope.codex
	}
	return filepath.Join(n.home, ".codex")
}

func (n *Node) identityReader() codexterminal.Identity {
	return codexterminal.Identity{
		Pool:      n.codexPool,
		Tracker:   &n.codexPanes,
		Reads:     &n.codexPaneReads,
		Processes: &n.paneProcessesSeen,
		Hooks:     &n.hookBook,
		State:     n.state,
		Source:    n,
		Home:      n.codexHome(),
	}
}

type archiveChanges struct{ nodekit.StaleZstDirCache }

func (a *archiveChanges) Begin(now time.Time, window time.Duration) codexhistory.StalePass {
	return a.NewPass(now, window)
}
func init() {
	codexhistory.UseArchiveCache(func() codexhistory.ArchiveCache { return &archiveChanges{} })
}
