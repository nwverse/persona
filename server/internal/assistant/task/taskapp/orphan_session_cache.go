package taskapp

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type orphanMachineList struct {
	sessions []proto.Session
	complete bool
}

// OrphanSessionCache memoizes per-machine session snapshots and per-session
// live-node absence probes across a single orphanWatch pass.
type OrphanSessionCache struct {
	lists  map[string]orphanMachineList
	failed map[string]bool
	probed map[[2]string]bool
}

// NewOrphanSessionCache returns a fresh cache for one orphanWatch pass.
func NewOrphanSessionCache() *OrphanSessionCache {
	return &OrphanSessionCache{
		lists:  map[string]orphanMachineList{},
		failed: map[string]bool{},
		probed: map[[2]string]bool{},
	}
}

// Resolve looks up sessionID on a reachable machine for orphan evaluation.
// It resolves exact IDs and unique session aliases via FindListedSession,
// refuses to infer absence from an incomplete snapshot, and verifies unlisted
// sessions past reconnectWait against probeMissing before confirming absence.
// Returning ok=false tells orphanWatch to leave the task's prior state intact.
func (c *OrphanSessionCache) Resolve(
	machine, sessionID string,
	connected time.Time,
	reconnectWait time.Duration,
	now time.Time,
	fetch func(machine string) (sessions []proto.Session, complete bool, err error),
	probeMissing func(machine, sessionID string) bool,
) (sess proto.Session, listed, ok bool) {
	if c == nil {
		c = NewOrphanSessionCache()
	}
	entry, asked := c.lists[machine]
	if !asked && !c.failed[machine] {
		got, complete, err := fetch(machine)
		if err != nil {
			c.failed[machine] = true
		} else {
			entry = orphanMachineList{sessions: got, complete: complete}
			c.lists[machine] = entry
		}
	}
	if c.failed[machine] {
		return proto.Session{}, false, false
	}
	if row, found := FindListedSession(entry.sessions, sessionID); found {
		return row, true, true
	}
	if !entry.complete {
		return proto.Session{}, false, false
	}
	if !connected.IsZero() && now.Sub(connected) < reconnectWait {
		return proto.Session{}, false, true
	}
	if probeMissing != nil {
		key := [2]string{machine, sessionID}
		missing, checked := c.probed[key]
		if !checked {
			missing = probeMissing(machine, sessionID)
			c.probed[key] = missing
		}
		if !missing {
			return proto.Session{}, false, false
		}
	}
	return proto.Session{}, false, true
}
