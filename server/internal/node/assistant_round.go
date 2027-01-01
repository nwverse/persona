package node

import (
	"cmp"
	"context"
	"sync/atomic"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// spawnRound is how a process starts for a round or a pending assistant rewind: resumed at anchor, with tool set
// toolSet. When rewind is true, the process is a normal full-tool conversation resuming at a rewind anchor (fail-closed
// on anchor rejection, never a supervision round). The zero value is an ordinary start, with every tool.
type spawnRound struct {
	anchor, toolSet string
	rewind          bool
}

var assistantSettle atomic.Int64 // ns; 0 means time.Second (tests only: shortSettle; atomic as timers outlive a test)

// settleFor is the quiet period before a non-working process settles (1s default; Claude Code starts notification turns 7–26 ms after result).
func settleFor() time.Duration { return cmp.Or(time.Duration(assistantSettle.Load()), time.Second) }

func (n *Node) RoundTranscript(id string) (nodeassistant.RoundAnchor, error) {
	tr, err := nodeassistant.ParseRoundAnchor(n.TranscriptPath(id))
	if err != nil {
		n.logf("assistant %s: read its transcript for the round: %v", id, err)
	}
	return tr, err
}

func (n *Node) InstalledClaude(ctx context.Context) string {
	return n.claudeV.last.Get(ctx, claudeVersionOf)
}

func (n *Node) roundActivity(p *nodeassistant.Process) bool {
	return n.subagentUnder(p) || n.hookFlights.active(p.ID())
}

// settleSoon has p, a round's process that just printed a line, looked at once it may have settled (roundSettled).
func (n *Node) settleSoon(p *nodeassistant.Process) {
	if p.ArmSettle() {
		n.lookSettled(p, settleFor())
	}
}

// lookSettled has the connection p is on by then look at it after wait.
func (n *Node) lookSettled(p *nodeassistant.Process, wait time.Duration) {
	time.AfterFunc(wait, func() { ownerOf(p, n).roundSettled(p) })
}

// roundSettled looks at p, a round's process, until it settled: then its row goes to the manager as no longer working
// (assistantSessionsIn), so a supervision message it kept back goes in now, and p, marked to retire, is let go, so the
// conversation's next message starts a process with every tool (admitAssistant). Under the conversation's assistantLife
// lock, as a send replaces a process; the owner looks again before removal.
func (n *Node) roundSettled(p *nodeassistant.Process) {
	subagentActive := p.Alive() && n.subagentUnder(p)
	again, terminalsOnly, retire, gone, wait := p.SettledNow(subagentActive, settleFor())
	if gone {
		return
	}
	if again {
		if terminalsOnly {
			n.settleConversationEdit(p)
		}
		n.lookSettled(p, wait)
		return
	}
	n.settleConversationEdit(p)
	if retire {
		n.seat().RetireRound(n.assistantExec(), n.state, n.processes.Recoveries(), p, settleFor(), n.roundActivity)
	}
	n.notifySessionsSoon()
}

// The write boundary asks for the logical conversation even on a forked MCP call.
func (n *Node) canonicalAssistantSession(id string) string {
	return cmp.Or(n.processes.RoundParent(n.state, id), id)
}
