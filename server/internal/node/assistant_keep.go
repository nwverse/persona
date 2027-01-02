package node

import (
	"log"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// A resident node keeps headless conversations across a hub restart/reconnect (docs/operations/hub-restart.md "Chats
// not interrupted: hosting by the resident node"): the Node serving the connection changes (attach.go) but the assistant
// processes, turns, tasks and monitors go on, and the next Node takes them over so new output reaches the hub. Without
// a resident node (`node --stdio` serving the hub itself) the processes end with the connection: Serve returns only
// after reapAssistants stops and stops them (StopAndWait), else they would run beside the next node's processes (#4259).

// AssistantsBusy reports live turns, compactions and background work.
func AssistantsBusy() bool {
	var busy bool
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		turn, compacting, _, tasks := p.Activity()
		busy = p.Alive() && (turn || compacting || tasks > 0)
		return !busy
	})
	return busy
}

// keeperStopGrace is how long StopAndWait gives conversations to end on SIGTERM before it kills their process
// groups; keeperKillWait bounds the wait after that SIGKILL. Variables so tests can doctor.Shorten them.
var (
	keeperStopGrace = 5 * time.Second
	keeperKillWait  = 2 * time.Second
)

// residentShare is what the connections of a resident node use together: the conversations they hand on, their recovery
// chains, the warm cache connections and the gate proxy whose addresses the kept processes hold.
type residentShare struct {
	kept *nodeassistant.Resident
	// gates is the process's gate proxy: the conversations kept hold their addresses at it (larkgate.Connection).
	gates larkgate.Gates
	// reviews is the connection a Codex review that outlived its own is asked on.
	reviews sessionexec.LoadedConnection[reviewSeat]
}

func newResidentShare() *residentShare {
	recoveries, warm := nodeassistant.NewRecoveries(), nodeassistant.NewWarmPool()
	return &residentShare{kept: nodeassistant.NewResident(recoveries, warm)}
}

// joins has n be one of its connections, before n serves.
func (r *residentShare) joins(n *Node) {
	n.commands.Share(&r.gates)
	n.processes.JoinResident(r.kept)
	n.reviews = &r.reviews
}

// end ends what is kept, after the last connection handed it over.
func (r *residentShare) end() {
	if left := r.kept.End(residentEnd{}, keeperStopGrace, keeperKillWait); left > 0 {
		log.Printf("node: %d kept conversations still running after SIGKILL", left)
	}
	if armed, _, _ := runnerHandoverArmed(); !armed {
		if sources := r.gates.Existing().Sources(); sources != nil {
			sources.Close()
		}
	}
}

// seat is n's place among the connections of its node process.
func (n *Node) seat() nodeassistant.Seat {
	return nodeassistant.NewSeat(n.processes.Resident(), n, &n.processes, n.commands.Policy())
}

// ownerOf is the Node p is on, n before it has one.
func ownerOf(p *nodeassistant.Process, n *Node) *Node {
	if o, _ := p.Connection().(*Node); o != nil {
		return o
	}
	return n
}

// AssistantLog is where a process on n says what went wrong.
func (n *Node) AssistantLog(format string, args ...any) { n.logf(format, args...) }

// adoptionOutput sends the process owner's results to the hub and the launcher.
type adoptionOutput struct{ n *Node }

func (a adoptionOutput) Replay(adopted []*nodeassistant.Process) {
	n := a.n
	for _, p := range adopted {
		n.deltaOrder.Lock()
		if text := p.UnfinishedText(); text != "" {
			n.notifyLive(p, text)
		}
		n.deltaOrder.Unlock()
		if p.Codex() != nil {
			nodeassistant.ScheduleTaskSync(p, false, commitTaskRead)
		}
	}
	if len(adopted) > 0 {
		n.logger.Printf("took over %d running conversations from the last hub connection", len(adopted))
		n.notifySessions()
	}
}

func (a adoptionOutput) Retry(p *nodeassistant.Process, chain *nodeassistant.Recovery, text string, kinds []string) bool {
	return a.n.recoverAssistantResult(p, chain, true, text, kinds...)
}

func (a adoptionOutput) Finish(p *nodeassistant.Process, chain *nodeassistant.Recovery) {
	a.n.finishAssistantRecovery(p, chain, func(on *nodeassistant.Process) (nodeassistant.ChainEnd, bool) {
		return a.n.processes.Recoveries().End(p.ID(), chain, on)
	})
}
