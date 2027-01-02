package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

func (n *Node) PaneHostStartTime(pane string) time.Time {
	if n.hosts != nil {
		if ref := n.hosts.Ref(pane); ref.Kind == host.Herdr {
			if hh, ok := n.hosts.Get(host.Herdr).(*herdrHost); ok {
				return hh.ServerStartedAtCached(ref.ID)
			}
		}
	}
	return time.Time{}
}

func (n *Node) RestartBoundaryForPane(pane string) time.Time {
	return record.RestartBoundary(n.boot.node, n.boot.host, n.PaneHostStartTime(pane))
}

func (n *Node) PaneHostAnswered(pane string) bool {
	kind := n.hosts.Ref(pane).Kind
	if n.sessionScope != nil || n.hosts.Get(kind) == nil {
		return true
	}
	answered := n.panes.View().HostAnswered(kind)
	return answered
}

func (n *Node) openClaudeSessions(pass *claudeRound) (map[string]bool, bool) {
	procs, complete := n.liveClaudesCheckedIn(pass)
	open := map[string]bool{}
	for _, c := range procs {
		if !c.Spare && c.SessionID != "" {
			open[c.SessionID] = true
		}
	}
	return open, complete
}

func (n *Node) restartEvidence(p *claudeRound) sessionlist.Restart {
	return sessionlist.NewRestart(n.state, n.boot.node, n.boot.host, n, func() (map[string]bool, bool) { return n.openClaudeSessions(p) }, n.logger)
}
