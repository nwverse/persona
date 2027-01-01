package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
)

func (n *Node) blockedSessions() scan.Blocking {
	return n.namedSessions.At(&n.mu, n.dir, n.logger)
}

func (n *Node) setBlockedHerdrSessions(names []string) {
	if n.blockedSessions().Apply(names, n.hosts, &n.panes, &n.terms, n.peer) {
		forgetOfflineScan()
	}
}

func (n *Node) noteHerdrSessionID(sid, sess string) {
	if n.blockedSessions().Note(sid, sess) {
		forgetOfflineScan()
	}
}

func (n *Node) herdrSessionIDBlocked(sid string) bool {
	return n.blockedSessions().Contains(sid, n.state) && !n.isAssistantSession(sid) && !n.listPolicy.KeepHas(sid)
}

// claudeProcHerdrSession reads the named herdr session of a running claude process from its environment ("" if none).
func (n *Node) claudeProcHerdrSession(c claudeProc) string {
	if paneEnvOfPID == nil || c.pid <= 0 {
		return ""
	}
	env := paneEnvOfPID(c.pid)
	if len(env) == 0 {
		return ""
	}
	return herdr.EnvSession(func(name string) string { return env[name] })
}

func init() {
	nodeRPC("herdr.sessions.list", func(n *Node, ctx context.Context, _ json.RawMessage) (any, error) {
		return scan.ListHerdrSessions(ctx, n.hosts)
	})
}

func (n *Node) herdrSessionBlocked(name string) bool { return n.blockedSessions().Has(name) }
func (n *Node) paneHerdrSession(pane string) string  { return scan.PaneSession(pane) }
func (n *Node) paneHerdrSessionBlocked(pane string) bool {
	return n.blockedSessions().PaneBlocked(pane)
}
