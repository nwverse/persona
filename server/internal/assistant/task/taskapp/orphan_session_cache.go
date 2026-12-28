package taskapp

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultOrphanPassProbeBudget bounds total wall-clock time spent on live-node
	// absence probes across a single orphanWatch or briefDirections pass.
	DefaultOrphanPassProbeBudget = 16 * time.Second
	// DefaultOrphanPassMaxProbes bounds total live-node absence probes in one pass.
	DefaultOrphanPassMaxProbes = 16
)

type orphanMachineList struct {
	sessions []proto.Session
	complete bool
}

// OrphanSessionCache memoizes per-machine session snapshots, per-session probe
// verdicts, per-machine single-pass circuit breakers, and sessions.list fallback
// snapshots across a single orphanWatch or briefDirections pass.
type OrphanSessionCache struct {
	lists         map[string]orphanMachineList
	failed        map[string]bool
	probed        map[[2]string]bool
	tripped       map[string]bool
	fallbackLists map[string]orphanMachineList
	probeBudget   time.Duration
	probeSpent    time.Duration
	probeCount    int
	maxProbes     int
	nowFn         func() time.Time
}

// NewOrphanSessionCache returns a fresh cache for one orphanWatch or briefDirections pass.
func NewOrphanSessionCache() *OrphanSessionCache {
	return &OrphanSessionCache{
		lists:         map[string]orphanMachineList{},
		failed:        map[string]bool{},
		probed:        map[[2]string]bool{},
		tripped:       map[string]bool{},
		fallbackLists: map[string]orphanMachineList{},
		probeBudget:   DefaultOrphanPassProbeBudget,
		maxProbes:     DefaultOrphanPassMaxProbes,
		nowFn:         time.Now,
	}
}

// WithProbeLimits overrides the per-pass total probe time budget, maximum probe
// call count, and clock used to measure probe elapsed time.
func (c *OrphanSessionCache) WithProbeLimits(budget time.Duration, maxProbes int, nowFn func() time.Time) *OrphanSessionCache {
	if c == nil {
		c = NewOrphanSessionCache()
	}
	c.probeBudget = budget
	c.maxProbes = maxProbes
	if nowFn != nil {
		c.nowFn = nowFn
	}
	return c
}

func (c *OrphanSessionCache) clockNow() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func findListedSessionStatus(list []proto.Session, id string) (row proto.Session, found, ambiguous bool) {
	var aliasMatch proto.Session
	aliases := 0
	for _, c := range list {
		if c.SessionID == id {
			return c, true, false
		}
		if slices.Contains(c.Aliases(), id) {
			aliasMatch = c
			aliases++
		}
	}
	if aliases == 1 {
		return aliasMatch, true, false
	}
	if aliases > 1 {
		return proto.Session{}, false, true
	}
	return proto.Session{}, false, false
}

// Resolve looks up sessionID on a reachable machine for orphan evaluation.
// It resolves exact IDs and unique session aliases, fails closed locally on
// ambiguous alias collisions or incomplete snapshots, short-circuits machines
// whose probe already failed in this pass, reuses one sessions.list fallback
// snapshot per machine, and bounds total per-pass probe budget.
// Returning ok=false tells orphanWatch to leave the task's prior state intact.
func (c *OrphanSessionCache) Resolve(
	machine, sessionID string,
	connected time.Time,
	reconnectWait time.Duration,
	now time.Time,
	fetch func(machine string) (sessions []proto.Session, complete bool, err error),
	probe func(machine, sessionID string, remaining time.Duration) (missing, tripMachine bool, fallback []proto.Session, fallbackComplete, hasFallback bool),
) (sess proto.Session, listed, ok bool) {
	if c == nil {
		c = NewOrphanSessionCache()
	}
	if machine == "" || strings.TrimSpace(sessionID) == "" {
		return proto.Session{}, false, false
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
	if row, found, ambiguous := findListedSessionStatus(entry.sessions, sessionID); found {
		return row, true, true
	} else if ambiguous {
		return proto.Session{}, false, false
	}
	if !entry.complete {
		return proto.Session{}, false, false
	}
	if !connected.IsZero() && now.Sub(connected) < reconnectWait {
		return proto.Session{}, false, true
	}
	if probe != nil {
		key := [2]string{machine, sessionID}
		if missing, checked := c.probed[key]; checked {
			if !missing {
				return proto.Session{}, false, false
			}
			return proto.Session{}, false, true
		}
		if fb, hasFB := c.fallbackLists[machine]; hasFB {
			_, found, ambiguous := findListedSessionStatus(fb.sessions, sessionID)
			missing := fb.complete && !found && !ambiguous
			c.probed[key] = missing
			if !missing {
				return proto.Session{}, false, false
			}
			return proto.Session{}, false, true
		}
		if c.tripped[machine] {
			return proto.Session{}, false, false
		}
		if c.maxProbes > 0 && c.probeCount >= c.maxProbes {
			return proto.Session{}, false, false
		}
		var remaining time.Duration
		if c.probeBudget > 0 {
			remaining = c.probeBudget - c.probeSpent
			if remaining <= 0 {
				return proto.Session{}, false, false
			}
		}
		started := c.clockNow()
		missing, tripMachine, fallback, fallbackComplete, hasFallback := probe(machine, sessionID, remaining)
		if elapsed := c.clockNow().Sub(started); elapsed > 0 {
			c.probeSpent += elapsed
		}
		c.probeCount++
		if hasFallback {
			c.fallbackLists[machine] = orphanMachineList{sessions: fallback, complete: fallbackComplete}
			_, found, ambiguous := findListedSessionStatus(fallback, sessionID)
			if !fallbackComplete || found || ambiguous {
				missing = false
			}
		}
		if tripMachine {
			c.tripped[machine] = true
			return proto.Session{}, false, false
		}
		c.probed[key] = missing
		if !missing {
			return proto.Session{}, false, false
		}
	}
	return proto.Session{}, false, true
}
