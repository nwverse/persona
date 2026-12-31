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
}

// PaneTracker records when each Codex pane's current Codex process appeared,
// detects quick restarts in the same pane, tracks stale bindings observed while
// a pane was not running Codex, and remembers which live pane rows came from a
// directory rollout guess so daemon join/release never acts on a guess.
// The zero value is ready to use.
type PaneTracker struct {
	mu          sync.Mutex
	initialized bool
	panes       map[string]trackedCodexPane
	idleBound   map[string]string
	guessed     map[string]string // pane -> guessed session id
}

// Observe reconciles the Codex panes seen in the current host scan.
//
// On the first call, already-present Codex panes get a zero appearedAt (they
// existed before the node started). Subsequent appearances — including a new
// Codex in a reopened pane or a quick restart detected by PID/start/reported
// identity change — get appearedAt = now and are reported in restarted when an
// earlier binding on that pane must not carry over. left lists panes that were
// running Codex on the previous scan and are no longer running Codex.
func (t *PaneTracker) Observe(
	codex []host.Agent,
	allBound map[string]string,
	starting func(pane string) bool,
	pidOf func(host.Agent) (int, string),
	heard map[string]bool,
	now time.Time,
) (restarted map[string]bool, left []string) {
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
	defer t.mu.Unlock()
	if t.panes == nil {
		t.panes = map[string]trackedCodexPane{}
	}
	if t.idleBound == nil {
		t.idleBound = map[string]string{}
	}
	first := !t.initialized
	t.initialized = true

	if first {
		for _, s := range samples {
			t.panes[s.pane] = trackedCodexPane{
				appearedAt: time.Time{},
				pid:        s.pid,
				pidStart:   s.pidStart,
				reported:   s.reported,
			}
		}
	} else {
		for pane := range t.panes {
			if current[pane] {
				continue
			}
			if heard != nil && !heard[host.ParsePane(pane).Kind] {
				continue
			}
			delete(t.panes, pane)
			left = append(left, pane)
		}
		slices.Sort(left)
		for _, s := range samples {
			prev, existed := t.panes[s.pane]
			if !existed {
				t.panes[s.pane] = trackedCodexPane{
					appearedAt: now,
					pid:        s.pid,
					pidStart:   s.pidStart,
					reported:   s.reported,
				}
				if !s.starting && s.bound != "" && t.idleBound[s.pane] == s.bound {
					if restarted == nil {
						restarted = map[string]bool{}
					}
					restarted[s.pane] = true
				}
				delete(t.idleBound, s.pane)
				continue
			}
			pidChanged := prev.pid > 0 && s.pid > 0 &&
				(s.pid != prev.pid || (prev.pidStart != "" && s.pidStart != "" && s.pidStart != prev.pidStart))
			reportedChanged := prev.reported != "" && s.reported != prev.reported
			if (pidChanged || reportedChanged) && !s.starting {
				t.panes[s.pane] = trackedCodexPane{
					appearedAt: now,
					pid:        s.pid,
					pidStart:   s.pidStart,
					reported:   s.reported,
				}
				if restarted == nil {
					restarted = map[string]bool{}
				}
				restarted[s.pane] = true
				continue
			}
			if s.pid > 0 {
				prev.pid, prev.pidStart = s.pid, s.pidStart
			}
			if s.reported != "" {
				prev.reported = s.reported
			}
			t.panes[s.pane] = prev
		}
	}

	for pane := range t.idleBound {
		if current[pane] || idleStarting[pane] || allBound[pane] == "" {
			delete(t.idleBound, pane)
		}
	}
	for pane, bound := range allBound {
		if bound == "" || current[pane] || idleStarting[pane] {
			continue
		}
		if heard != nil && !heard[host.ParsePane(pane).Kind] {
			continue
		}
		t.idleBound[pane] = bound
	}
	return restarted, left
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

// AllowRolloutGuess reports whether a rollout last modified at mtime may be
// guessed for pane. A Codex that appeared after the node started never falls
// back to a rollout written before it appeared.
func (t *PaneTracker) AllowRolloutGuess(pane string, mtime time.Time) bool {
	appeared := t.AppearedAt(pane)
	if appeared.IsZero() {
		return true
	}
	return !mtime.Before(appeared)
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
