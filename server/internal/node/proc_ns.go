package node

import (
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// PID namespace inspection and container-to-host translation live in
// agentexec/termhost/hostproc. These thin root adapters wire the node's
// processAlive/runningPIDs/procStartMark seams and map hostproc.PIDNSState to
// classic.PIDNSState without holding root package globals.

func toClassicPIDNS(state hostproc.PIDNSState) classic.PIDNSState {
	switch {
	case state.IsSame():
		return classic.PIDNSSame
	case state.IsForeign():
		return classic.PIDNSForeign
	default:
		return classic.PIDNSUnknown
	}
}

func procInnerNSPID(hostPID int) int { return hostproc.ProcInnerNSPID(hostPID) }

func classifyPeerPIDNS(peerHostPID int) (classic.PIDNSState, string) {
	state, ns := hostproc.ClassifyPeerPIDNS(peerHostPID)
	return toClassicPIDNS(state), ns
}

func translateNSPID(nsPID int, targetNS string) int {
	return hostproc.TranslateNSPID(nsPID, targetNS, processAlive, runningPIDs, procStartMark)
}

func translatePeerPID(connPeerHostPID, reportedPID int, reportedStart string) (int, string) {
	return hostproc.TranslatePeerPID(connPeerHostPID, reportedPID, reportedStart, processAlive, runningPIDs, procStartMark)
}

func translateHerdrPIDs(c *herdr.Client, pids []int) []int {
	if c == nil {
		return nil
	}
	return hostproc.TranslatePIDs(c.PeerPID(), pids, processAlive, runningPIDs, procStartMark)
}

func translateHerdrPIDChecked(c *herdr.Client, pid int) (int, bool) {
	if c == nil {
		return 0, false
	}
	return hostproc.TranslatePIDChecked(c.PeerPID(), pid, processAlive, runningPIDs, procStartMark)
}
