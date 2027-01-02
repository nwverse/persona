package node

import (
	"context"
	"maps"

	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) BuildRows(ctx context.Context, refreshAgents bool, pass *listRound) []proto.Session {
	if refreshAgents {
		_ = n.refreshHosts(ctx)
	}
	n.mu.Lock()
	v := n.panes.View()
	agents := maps.Collect(v.Agents())
	endedTraex := n.endedTraexLocked(agents)
	onList := v.OnAgentsListSnapshot() // replaced whole on every scan commit, never changed in place
	n.mu.Unlock()
	n.listPolicy.KeepLiveTranscripts(agents)

	n.checkMissingQueuedModels(agents)

	pass.rolloutFacts().readHomesOf(n)
	live := &listedPanes{n: n, pass: pass, agents: agents, rows: make([]*listedPane, 0, len(agents))}
	base := plainCLI{n}
	out, agyClaims := sessionlist.Merge(ctx, pass.round(), pass, agents, onList, endedTraex,
		n.publisher(), &n.listPolicy, n.home, live, n.sessionLaunch.Listed, n.books().Switches(),
		n, n, n.decorateIn, claudeCLI{base}, traexCLI{base}, codexCLI{base}, piCLI{base}, n.restartEvidence(pass.claudeFacts()), &n.cursor, n.processes.SettledCompactions())
	return n.publisher().Finish(out, agyClaims, live, n)
}
