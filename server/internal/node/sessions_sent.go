package node

import (
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// sendSessions writes list as sessions.changed unless the manager holds these very bytes already, or as the
// sessions.patch that makes the manager's copy list.
func (n *Node) sendSessions(list []proto.Session) {
	n.sendSessionsCheckedWithCompleteness(list, false, false, 0)
}

func (n *Node) sendSessionsChecked(list []proto.Session, checkGen bool, gen uint64) {
	n.sendSessionsCheckedWithCompleteness(list, false, checkGen, gen)
}

func (n *Node) sendSessionsCheckedWithCompleteness(list []proto.Session, incomplete, checkGen bool, gen uint64) {
	n.sent.Send(n.peer, list, incomplete, n.managerListPatch.Load(), checkGen, &n.outsideListGen, gen)
}

// sendRevs writes revs as sessions.revs; the manager's list is not the last one written any more.
func (n *Node) sendRevs(revs map[string]int64) {
	n.sent.SendRevs(n.peer, revs)
}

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
