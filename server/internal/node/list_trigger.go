package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

// pollAgents refreshes the hosts' state every second (only those due) and pushes sessions.changed on visible changes. Each
// watcher host is snapshotted on its own stream's changes and at most every slowSnapshot while live, independently of the
// other hosts: a herdr-core event never snapshots herdr and vice versa.
func (n *Node) pollAgents(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	last := map[string]time.Time{} // host kind → its last snapshot
	backoff := panes.NewHostFailBackoff()
	var listed time.Time
	for {
		sigs := n.signalSnapshot()
		kicked, ok := termherdr.NextChange(ctx, t.C, sigs, listed)
		if !ok {
			return
		}
		now := time.Now()
		var due []host.Host
		for _, h := range n.hosts.All() {
			if backoff.Skip(h.Kind(), now, kicked[h.Kind()]) {
				continue
			}
			sig, _ := n.watcherSignal(h.Kind())
			if termherdr.Due(n.hosts, &n.panes, sig, h.Kind(), last[h.Kind()], kicked[h.Kind()]) {
				due = append(due, h)
			}
		}
		// Host failures leave the last agent snapshot in place.
		if len(due) > 0 {
			failed, _ := n.refreshHostsWithFailures(ctx, due...)
			now = time.Now()
			for _, h := range due {
				last[h.Kind()] = now
				backoff.Record(h.Kind(), failed[h.Kind()], now)
			}
		}
		list, pass, at, kick := n.listing().Poll(ctx)
		listed = at
		if kick {
			n.ports.Kick() // a tool call ran: it may have started (or stopped) a server (ports.go)
		}
		if n.peer != nil {
			n.ownerLines.Feed(n.peer, list, ownerLinePoll{n, pass}) // the lines the Agents' transcripts gained, for the manager alone
		}
	}
}
