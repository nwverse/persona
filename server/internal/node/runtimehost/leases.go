package runtimehost

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/osproc"
)

// runtimeLeaseDisconnectGrace keeps session-scoped gate proxy leases alive across a brief non-overlapping socket
// disconnect so a surviving companion process (runtime-sdk RETRY_PRESENT = 1s) reconnecting with the same instance
// keeps its live Assistant workers' proxy URLs working, while still reclaiming leases if it never returns.
const runtimeLeaseDisconnectGrace = 15 * time.Second

type pendingLeaseRelease struct {
	instance string
	sessions []string
	timer    *time.Timer
}

func (rh *Host) leaseGrace() time.Duration {
	if rh.leaseDisconnectGrace > 0 {
		return rh.leaseDisconnectGrace
	}
	return runtimeLeaseDisconnectGrace
}

func (rh *Host) releaseSessionGates(sessions []string) {
	if len(sessions) == 0 {
		return
	}
	rh.mu.Lock()
	n, release := rh.hub.Load(), rh.releaseGates
	rh.mu.Unlock()
	if n != nil {
		if current := n.proofs.GateReleaser(); current != nil {
			release = current
		}
	}
	if release != nil {
		release(sessions)
	}
}

func (rh *Host) scheduleSessionGateRelease(h *runtimeowner.Conn, procID osproc.ProcIdentity, released []string) {
	if len(released) == 0 {
		return
	}
	at := h.Facts()
	id, instance, pid := at.Hello().Runtime, at.Hello().Instance, at.PID()
	dead := pid > 0 && procID.Start != "" && !procID.StillIs(pid)

	var immediate []string
	rh.mu.Lock()
	if id == "" || rh.closed {
		immediate = released
	} else if activeInst, connected := rh.reg.ActiveInstance(id); connected {
		// Another connection for id is already active: same-instance reconnect preserves leases, and
		// different-instance takeover already handled replacement in onRuntimeHello.
		_ = activeInst
	} else if dead {
		immediate = released
		if prev := rh.pendingReleases[id]; prev != nil {
			prev.timer.Stop()
			delete(rh.pendingReleases, id)
			immediate = runtimeextras.MergeUniqueStrings(prev.sessions, immediate)
		}
	} else {
		if rh.pendingReleases == nil {
			rh.pendingReleases = map[string]*pendingLeaseRelease{}
		}
		sessions := released
		if prev := rh.pendingReleases[id]; prev != nil {
			prev.timer.Stop()
			if prev.instance != "" && instance != "" && prev.instance != instance {
				immediate = prev.sessions
			} else {
				sessions = runtimeextras.MergeUniqueStrings(prev.sessions, sessions)
			}
		}
		entry := &pendingLeaseRelease{instance: instance, sessions: sessions}
		grace := rh.leaseGrace()
		entry.timer = time.AfterFunc(grace, func() { rh.expirePendingLeaseRelease(id, entry) })
		rh.pendingReleases[id] = entry
	}
	rh.mu.Unlock()
	rh.releaseSessionGates(immediate)
}

func (rh *Host) expirePendingLeaseRelease(id string, entry *pendingLeaseRelease) {
	rh.mu.Lock()
	if rh.pendingReleases[id] != entry {
		rh.mu.Unlock()
		return
	}
	if activeInst, connected := rh.reg.ActiveInstance(id); connected && (activeInst == "" || entry.instance == "" || activeInst == entry.instance) {
		delete(rh.pendingReleases, id)
		rh.mu.Unlock()
		return
	}
	delete(rh.pendingReleases, id)
	sessions := rh.reg.UnownedSessions(entry.sessions)
	rh.mu.Unlock()
	rh.releaseSessionGates(sessions)
}

func (rh *Host) onRuntimeHello(id, instance string, replacedSessions []string) {
	var toRelease []string
	rh.mu.Lock()
	if prev := rh.pendingReleases[id]; prev != nil {
		prev.timer.Stop()
		delete(rh.pendingReleases, id)
		if prev.instance != "" && instance != "" && prev.instance != instance {
			toRelease = append(toRelease, prev.sessions...)
		}
	}
	rh.mu.Unlock()
	toRelease = runtimeextras.MergeUniqueStrings(toRelease, replacedSessions)
	rh.releaseSessionGates(toRelease)
}

func (rh *Host) cancelPendingLeaseReleases() {
	rh.mu.Lock()
	rh.closed = true
	for id, entry := range rh.pendingReleases {
		entry.timer.Stop()
		delete(rh.pendingReleases, id)
	}
	rh.mu.Unlock()
}
