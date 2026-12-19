// Package agystop adapts the Node Antigravity session projection to the pure
// turnfsm StopGate. It owns only the typed evidence mapping; the fail-closed
// decision lives in internal/agentexec/agy/turnfsm. The Node root keeps the
// runtime RPC and lock ownership and calls Decide with the registry's driving
// predicate.
//
//persona:layer library
package agystop

import (
	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
	"github.com/nwverse/persona/server/internal/proto"
)

// Evidence maps one pushed Antigravity session row plus the registry's
// foreground-driving predicate into the kernel's strongly typed evidence.
//
// turnActive is n.runtimes.agyTurnActive for the connection: an in-flight or
// unsettled driving call. It is deliberately conservative (the settle window
// still counts), so a positive value fails closed.
func Evidence(row proto.Session, turnActive bool) turnfsm.StopEvidence {
	return turnfsm.StopEvidence{
		Status:           status(row.Status),
		ApprovalPending:  row.PendingInteractions > 0,
		ForegroundActive: turnActive,
		// Either positive background projection means the Working state is held
		// by background work rather than a live foreground step (#32423).
		BackgroundHeld: row.BackgroundWorking || row.BackgroundWaiting,
	}
}

// Decide returns the StopGate decision for one session.
func Decide(row proto.Session, turnActive bool) turnfsm.StopDecision {
	return turnfsm.DecideStopBackground(Evidence(row, turnActive))
}

// Allow reports whether stop_background may be forwarded for the row.
func Allow(row proto.Session, turnActive bool) bool {
	return Decide(row, turnActive).Allow
}

func status(s string) turnfsm.StopStatus {
	switch s {
	case proto.StatusWorking:
		return turnfsm.StopStatusWorking
	case proto.StatusBlocked:
		return turnfsm.StopStatusBlocked
	case proto.StatusDone:
		return turnfsm.StopStatusDone
	case proto.StatusIdle:
		return turnfsm.StopStatusIdle
	default:
		return turnfsm.StopStatusOther
	}
}
