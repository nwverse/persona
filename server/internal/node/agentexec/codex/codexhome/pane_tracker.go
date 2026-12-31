package codexhome

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// IsCodexAgent reports whether a host agent identifier denotes Codex.
func IsCodexAgent(agent string) bool { return agent == "codex" }

type trackedCodexPane struct {
	appearedAt time.Time // zero for panes already running Codex on the node's first scan
	pid        int
	pidStart   string
	reported   string
	excludedID string // previous session on a restarted pane that must never be guessed again
}

// PaneUpdate is a planned state transition produced by PlanObserve without
// mutating PaneTracker. Call Commit inside PaneBook.CommitScan's atomic commit
// hook so stale or rejected scans never mutate tracker state.
type PaneUpdate struct {
	valid    bool
	lastScan time.Time
	panes    map[string]trackedCodexPane
	idle     map[string]string
}

// PaneTracker records when each Codex pane's current Codex process appeared,
// detects quick restarts in the same pane, tracks stale bindings observed while
// a pane was not running Codex, remembers which live pane rows came from a
// directory rollout guess, and tracks panes whose host confirms Codex is still
// running while identity lookup transiently failed.
// The zero value is ready to use.
type PaneTracker struct {
	mu              sync.Mutex
	initialized     bool
	lastScan        time.Time
	panes           map[string]trackedCodexPane
	idleBound       map[string]string
	guessed         map[string]string // pane -> guessed session id
	unknownIdentity map[string]string // pane -> preserved bound session id on transient lookup failure
}

// PlanObserve computes the next PaneTracker state against the current host scan
// without mutating t. Call Commit only if PaneBook.CommitScan commits this scan.
//
// On the first scan, already-present Codex panes get a zero appearedAt (they
// existed before the node started). Subsequent appearances — including a new
// Codex in a reopened pane or a quick restart detected by PID/start/reported
// identity change — record appearedAt (bounded by the previous scan time so a
// rollout created between scans is not falsely rejected, while rollouts created
// before the prior scan are always rejected) and are reported in restarted when
// an earlier binding on that pane must not carry over.
func (t *PaneTracker) PlanObserve(
	codex []host.Agent,
	allBound map[string]string,
	starting func(pane string) bool,
	pidOf func(host.Agent) (int, string),
	heard map[string]bool,
	now time.Time,
) (update PaneUpdate, restarted map[string]bool, left []string) {
	type sample struct {
		pane     string
		pid      int
		pidStart string
		reported string
		starting bool
		bound    string
	}
	samples := make([]sample, 0, len(codex))
	current := make(map[string]bool, len(codex))
	for _, a := range codex {
		if a.PaneID == "" {
			continue
		}
		current[a.PaneID] = true
		pid, start := 0, ""
		if pidOf != nil {
			pid, start = pidOf(a)
		}
		isStarting := starting != nil && starting(a.PaneID)
		samples = append(samples, sample{
			pane:     a.PaneID,
			pid:      pid,
			pidStart: start,
			reported: a.SessionID(),
			starting: isStarting,
			bound:    allBound[a.PaneID],
		})
	}
	idleStarting := make(map[string]bool, len(allBound))
	if starting != nil {
		for pane := range allBound {
			if !current[pane] && starting(pane) {
				idleStarting[pane] = true
			}
		}
	}

	t.mu.Lock()
	first := !t.initialized
	prevScan := t.lastScan
	nextPanes := maps.Clone(t.panes)
	nextIdle := maps.Clone(t.idleBound)
	t.mu.Unlock()

	if nextPanes == nil {
		nextPanes = map[string]trackedCodexPane{}
	}
	if nextIdle == nil {
		nextIdle = map[string]string{}
	}

	appeared := now
	if !prevScan.IsZero() && prevScan.Before(now) {
		appeared = prevScan
	}

	if first {
		for _, s := range samples {
			nextPanes[s.pane] = trackedCodexPane{
				appearedAt: time.Time{},
				pid:        s.pid,
				pidStart:   s.pidStart,
				reported:   s.reported,
			}
		}
	} else {
		for pane := range nextPanes {
			if current[pane] {
				continue
			}
			if heard != nil && !heard[host.ParsePane(pane).Kind] {
				continue
			}
			delete(nextPanes, pane)
			left = append(left, pane)
		}
		slices.Sort(left)
		for _, s := range samples {
			prev, existed := nextPanes[s.pane]
			if !existed {
				excluded := ""
				if !s.starting && s.bound != "" && nextIdle[s.pane] == s.bound {
					if restarted == nil {
						restarted = map[string]bool{}
					}
					restarted[s.pane] = true
					excluded = s.bound
				}
				nextPanes[s.pane] = trackedCodexPane{
					appearedAt: appeared,
					pid:        s.pid,
					pidStart:   s.pidStart,
					reported:   s.reported,
					excludedID: excluded,
				}
				delete(nextIdle, s.pane)
				continue
			}
			pidChanged := prev.pid > 0 && s.pid > 0 &&
				(s.pid != prev.pid || (prev.pidStart != "" && s.pidStart != "" && s.pidStart != prev.pidStart))
			reportedChanged := prev.reported != "" && s.reported != prev.reported
			if (pidChanged || reportedChanged) && !s.starting {
				excluded := prev.reported
				if excluded == "" {
					excluded = s.bound
				}
				nextPanes[s.pane] = trackedCodexPane{
					appearedAt: appeared,
					pid:        s.pid,
					pidStart:   s.pidStart,
					reported:   s.reported,
					excludedID: excluded,
				}
				if restarted == nil {
					restarted = map[string]bool{}
				}
				restarted[s.pane] = true
				continue
			}
			// Preserve the last valid startMark when a transient read misses it for the same PID.
			if s.pid > 0 {
				if s.pid == prev.pid && s.pidStart == "" {
					// Keep prev.pidStart intact.
				} else {
					prev.pid, prev.pidStart = s.pid, s.pidStart
				}
			}
			if s.reported != "" {
				prev.reported = s.reported
			}
			nextPanes[s.pane] = prev
		}
	}

	for pane := range nextIdle {
		if current[pane] || idleStarting[pane] || allBound[pane] == "" {
			delete(nextIdle, pane)
		}
	}
	for pane, bound := range allBound {
		if bound == "" || current[pane] || idleStarting[pane] {
			continue
		}
		if heard != nil && !heard[host.ParsePane(pane).Kind] {
			continue
		}
		nextIdle[pane] = bound
	}
	return PaneUpdate{
		valid:    true,
		lastScan: now,
		panes:    nextPanes,
		idle:     nextIdle,
	}, restarted, left
}

// Commit atomically applies a previously planned observation together with the
// scan's guessed-row provenance and temporarily-unknown-identity panes.
func (t *PaneTracker) Commit(update PaneUpdate, guessed, unknownIdentity map[string]string) {
	if t == nil || !update.valid {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.initialized = true
	t.lastScan = update.lastScan
	t.panes = maps.Clone(update.panes)
	t.idleBound = maps.Clone(update.idle)
	if len(guessed) == 0 {
		t.guessed = nil
	} else {
		t.guessed = maps.Clone(guessed)
	}
	if len(unknownIdentity) == 0 {
		t.unknownIdentity = nil
	} else {
		t.unknownIdentity = maps.Clone(unknownIdentity)
	}
}

// Observe is a convenience wrapper around PlanObserve + Commit for callers and
// tests that do not coordinate with PaneBook.CommitScan.
func (t *PaneTracker) Observe(
	codex []host.Agent,
	allBound map[string]string,
	starting func(pane string) bool,
	pidOf func(host.Agent) (int, string),
	heard map[string]bool,
	now time.Time,
) (restarted map[string]bool, left []string) {
	update, restarted, left := t.PlanObserve(codex, allBound, starting, pidOf, heard, now)
	t.mu.Lock()
	guessed := t.guessed
	unknown := t.unknownIdentity
	t.mu.Unlock()
	t.Commit(update, guessed, unknown)
	return restarted, left
}

// AppearedAtFrom returns pane's appearance timestamp from a planned update (or
// from committed state when update is invalid). Zero means the pane existed
// before the node started or is untracked.
func (t *PaneTracker) AppearedAtFrom(update PaneUpdate, pane string) time.Time {
	if pane == "" {
		return time.Time{}
	}
	if update.valid {
		return update.panes[pane].appearedAt
	}
	return t.AppearedAt(pane)
}

// AppearedAt returns when pane's current Codex appeared (zero if it existed
// before the node started or is untracked).
func (t *PaneTracker) AppearedAt(pane string) time.Time {
	if t == nil || pane == "" {
		return time.Time{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.panes[pane].appearedAt
}

// AllowRolloutGuessWith checks whether a rollout with session ID candidateID
// and creation timestamp createdAt may be guessed for pane against update (or
// committed state when update is invalid).
//
// A pre-startup pane (appearedAt.IsZero()) may use legacy fallback matching.
// A post-startup or restarted pane MUST have a known createdAt that is not
// before appearedAt, and may never re-claim the session it just replaced —
// file mtime alone is never sufficient because appending to an older thread
// updates mtime without creating a new thread.
func (t *PaneTracker) AllowRolloutGuessWith(update PaneUpdate, pane, candidateID string, createdAt time.Time) bool {
	var state trackedCodexPane
	if update.valid {
		state = update.panes[pane]
	} else if t != nil && pane != "" {
		t.mu.Lock()
		state = t.panes[pane]
		t.mu.Unlock()
	}
	if state.excludedID != "" && candidateID == state.excludedID {
		return false
	}
	if state.appearedAt.IsZero() {
		return true
	}
	if createdAt.IsZero() {
		return false
	}
	return !createdAt.Before(state.appearedAt)
}

// AllowRolloutGuess checks whether a rollout with candidateID and creation
// timestamp createdAt may be guessed for pane against committed tracker state.
func (t *PaneTracker) AllowRolloutGuess(pane, candidateID string, createdAt time.Time) bool {
	return t.AllowRolloutGuessWith(PaneUpdate{}, pane, candidateID, createdAt)
}

// SetGuessed replaces the set of panes whose current session ID came from a
// rollout-directory guess (pane -> session id).
func (t *PaneTracker) SetGuessed(guessed map[string]string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(guessed) == 0 {
		t.guessed = nil
		return
	}
	t.guessed = maps.Clone(guessed)
}

// IsGuessed reports whether session id in pane was assigned only by a fallback guess.
func (t *PaneTracker) IsGuessed(pane, id string) bool {
	if t == nil || pane == "" || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.guessed[pane] == id
}

// UnknownIdentitySessions returns sorted session IDs whose pane is still
// running Codex according to the terminal host but whose identity lookup
// transiently failed or timed out on the last committed scan.
func (t *PaneTracker) UnknownIdentitySessions() []string {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.unknownIdentity) == 0 {
		return nil
	}
	out := make([]string, 0, len(t.unknownIdentity))
	for _, id := range t.unknownIdentity {
		if id != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
