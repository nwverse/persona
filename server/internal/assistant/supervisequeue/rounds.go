package supervisequeue

import (
	"maps"
	"sync"
	"time"
)

// Rounds is how often conversations are followed up (#52130): the least time between two supervision rounds of one of
// them, and when each last got one. Its lock is taken last, and nothing is called under it.
type Rounds struct {
	mu sync.Mutex
	// When each last got a round, and when one was last accepted for it, which its queue may still hold.
	started, accepted map[string]time.Time
	// The interval that what is gathered, and what is queued, is held under now. Zero: nothing is held.
	gathered, queued time.Duration
}

// HoldGathered and HoldQueued note that a signal, or a queued round, waits because of interval.
func (r *Rounds) HoldGathered(interval time.Duration) { r.hold(&r.gathered, interval) }
func (r *Rounds) HoldQueued(interval time.Duration)   { r.hold(&r.queued, interval) }

func (r *Rounds) hold(held *time.Duration, interval time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*held = interval
}

// ReleaseGathered and ReleaseQueued report whether what waits does so for another interval than the one in effect. It
// then has to be looked at again, and counts as held no more.
func (r *Rounds) ReleaseGathered(interval time.Duration) bool {
	return r.release(&r.gathered, interval)
}
func (r *Rounds) ReleaseQueued(interval time.Duration) bool { return r.release(&r.queued, interval) }

func (r *Rounds) release(held *time.Duration, interval time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if *held == 0 || *held == interval {
		return false
	}
	*held = 0
	return true
}

// Start notes that a round reached conversation to at at, and Accept that one was accepted for it.
func (r *Rounds) Start(to string, at time.Time)  { r.note(&r.started, to, at) }
func (r *Rounds) Accept(to string, at time.Time) { r.note(&r.accepted, to, at) }

func (r *Rounds) note(times *map[string]time.Time, to string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if *times == nil {
		*times = map[string]time.Time{}
	}
	if at.After((*times)[to]) {
		(*times)[to] = at
	}
}

// Last is when a round last reached conversation to, or was accepted for it.
func (r *Rounds) Last(to string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started[to].After(r.accepted[to]) {
		return r.started[to]
	}
	return r.accepted[to]
}

// Wait is how long the next round of conversation to waits when nothing in it is urgent.
func (r *Rounds) Wait(to string, now time.Time, interval time.Duration) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.started[to]
	if !ok || interval <= 0 {
		return 0
	}
	return max(0, at.Add(interval).Sub(now))
}

// Restore takes in what another manager process noted (Started). What it held is looked at again.
func (r *Rounds) Restore(started map[string]time.Time) {
	r.HoldGathered(-1)
	for to, at := range started {
		r.Start(to, at)
	}
}

// Started is when each conversation last got a round.
func (r *Rounds) Started() map[string]time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.started)
}
