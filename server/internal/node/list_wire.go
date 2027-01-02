package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// onSessionsResync takes the manager's sessions.resync: a patch did not apply to its copy, so the whole list goes
// now.
func (n *Node) onSessionsResync(event string) bool {
	if event != nodeproto.EventSessionsResync {
		return false
	}
	n.sent.Reset()
	n.notifySessionsSoon()
	return true
}

func (n *Node) publisher() sessionlist.Publisher {
	gate := sessionlist.NewGate(&n.sessionListingPending, &n.personaStartedSessionsOnly, n.sessionConfigReady, n.state, n.runtimes)
	return gate.Publisher(&n.inventory, &n.sent, n.peer, &n.managerListPatch, &n.outsideListGen, &n.listingDrops, n.logger, n.botmuxPending)
}
func (n *Node) history() sessionlist.History {
	base := plainCLI{n}
	return n.publisher().History(&n.cursor, codexCLI{base}, claudeCLI{base}, traexCLI{base}, cursorCLI{base}, piCLI{base}, n, assistantRuntimeDriver{n}, func(sid, cwd string) bool { return n.listBlockedIn(sid, cwd, nil) })
}
func (n *Node) search() sessionlist.Search { return n.publisher().Search(&n.searchBook, n) }

func init() {
	nodeRPC(devicewire.MethodSessionsExists, func(n *Node, ctx context.Context, p devicewire.SessionsExistsParams) (devicewire.SessionsExistsReply, error) {
		return n.publisher().Exists(ctx, p)
	})
	nodeRPC(devicewire.MethodSessionsSearch, func(n *Node, ctx context.Context, p devicewire.SessionsSearchParams) (devicewire.SessionsSearchReply, error) {
		return n.search().Run(ctx, p)
	})
	nodeRPC("sessions.history", func(n *Node, ctx context.Context, p json.RawMessage) (historywire.Answer, error) {
		return n.history().Page(ctx, p)
	})
}

// NoteSessionStart remembers a SessionStart hook from a pane (rule 2).
func (n *Node) NoteSessionStart(pane, id string) {
	if pane == "" || !validID(id) {
		return
	}
	n.owners.Started(pane, id, time.Now())
}

func (n *Node) routes() sessionlist.Routes {
	return sessionlist.NewRoutes(&n.panes, &n.owners, n.codexPool, n.runtimes)
}
