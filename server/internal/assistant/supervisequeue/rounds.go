package supervisequeue

import "time"

// Rounds is how often conversations are followed up (#52130): the least time between two supervision rounds of one of
// them, and when each last got one. The supervise book's lock guards it.
type Rounds struct {
	interval time.Duration // as last applied to what waits
	started  map[string]time.Time
}

// Space notes that interval was applied to what waits, and reports whether the last one was another.
func (r *Rounds) Space(interval time.Duration) (changed bool) {
	changed = r.interval != interval
	r.interval = interval
	return changed
}

// Start notes that a round reached conversation to at at.
func (r *Rounds) Start(to string, at time.Time) {
	if r.started == nil {
		r.started = map[string]time.Time{}
	}
	if at.After(r.started[to]) {
		r.started[to] = at
	}
}

// Last is when a round last reached conversation to, or was accepted for it at told when that is later.
func (r *Rounds) Last(to string, told time.Time) time.Time {
	if at := r.started[to]; at.After(told) {
		return at
	}
	return told
}

// Wait is how long the next round of conversation to waits when nothing in it is urgent.
func (r *Rounds) Wait(to string, now time.Time, interval time.Duration) time.Duration {
	at, ok := r.started[to]
	if !ok || interval <= 0 {
		return 0
	}
	return max(0, at.Add(interval).Sub(now))
}

// Restore takes in what another manager process noted (Started).
func (r *Rounds) Restore(started map[string]time.Time) {
	for to, at := range started {
		r.Start(to, at)
	}
}

// Started is when each conversation last got a round.
func (r *Rounds) Started() map[string]time.Time { return r.started }
