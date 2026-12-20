package builtinmanager

import (
	"cmp"
	"context"
	"sync"
	"time"
)

// FirstConnectWait bounds how long client requests wait for the built-in manager's first bus connection, counted from
// the first request that waits. A policy budget, not a measurement.
const FirstConnectWait = 5 * time.Second

// Arrival is the built-in manager's first bus connection after this hub process started it. A hub slot says Ready to
// its edge as soon as it listens, and the manager dials the hub through the edge's port, so it can only connect once
// the edge routes clients to the slot (docs/operations/hub-restart.md "Blue-green switching: the hub's edge"). Until
// it does, a client's request waits for it instead of finding the manager away. The zero Arrival expects no manager:
// Wait returns at once.
type Arrival struct {
	mu     sync.Mutex
	wait   chan struct{} // open while requests wait; nil when there is nothing to wait for
	done   bool          // it connected, or a wait ran out: no request waits again
	timer  *time.Timer
	within time.Duration // FirstConnectWait when zero (tests set it)
}

// Expect makes requests wait for Arrived when the hub starts the built-in manager itself (builtin). Call it before the
// hub listens.
func (a *Arrival) Expect(builtin bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if builtin && !a.done && a.wait == nil {
		a.wait = make(chan struct{})
	}
}

// Arrived says the manager is on the bus: the requests that wait go on, and no request waits again.
func (a *Arrival) Arrived() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.done = true
	if a.wait != nil {
		close(a.wait)
		a.wait = nil
	}
	if a.timer != nil {
		a.timer.Stop()
	}
}

// Wait returns once the manager arrived, ctx ended, or the wait ran out (FirstConnectWait after the first request
// waited). After that no request waits again: a manager that does not come is answered as away, as without the wait.
func (a *Arrival) Wait(ctx context.Context) {
	a.mu.Lock()
	wait := a.wait
	if wait != nil && a.timer == nil {
		a.timer = time.AfterFunc(cmp.Or(a.within, FirstConnectWait), a.Arrived)
	}
	a.mu.Unlock()
	if wait == nil {
		return
	}
	select {
	case <-wait:
	case <-ctx.Done():
	}
}
