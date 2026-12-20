package roundbind

import (
	"context"
	"sync"
	"time"
)

// Judging counts, by task, the turn ends being handled (a receipt and the judgment after it), so that the sweep leaves
// them alone, and so that a service that stops waits until none is (Wait); once it is stopped for good (Stop), a
// judgment that ends applies nothing: it must not write after the next service has read the store. Its lock is a
// leaf. The zero value is ready to use.
type Judging struct {
	mu      sync.Mutex
	n       map[string]int
	idle    chan struct{} // closed once none is handled (Wait)
	stopped bool
	done    chan struct{} // closed by Stop (Done)
}

// Stop says that no judgment ending from now on is applied (Stopped), and ends the waits on Done.
func (j *Judging) Stop() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.stopped && j.done != nil {
		close(j.done)
	}
	j.stopped = true
}

// After waits d and says whether it did: false when ctx ends or Stop is called first, or by the time d is up. A
// judgment waiting to ask the model again stops waiting at once: a service is not kept past its drain by a wait whose
// end applies nothing.
func (j *Judging) After(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return !j.Stopped()
	case <-ctx.Done():
	case <-j.Done():
	}
	return false
}

// Done is closed once Stop is called (After).
func (j *Judging) Done() <-chan struct{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.done == nil {
		j.done = make(chan struct{})
		if j.stopped {
			close(j.done)
		}
	}
	return j.done
}

// Stopped says whether Stop was called.
func (j *Judging) Stopped() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stopped
}

// Add counts n more turn ends of task todo being handled (-1: one is done).
func (j *Judging) Add(todo string, n int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.n == nil {
		j.n = map[string]int{}
	}
	if j.n[todo] += n; j.n[todo] <= 0 {
		delete(j.n, todo)
	}
	if len(j.n) == 0 && j.idle != nil {
		close(j.idle)
		j.idle = nil
	}
}

// Enter counts one more turn end of task todo being handled, unless Stop was called: then it counts nothing and says
// false, and the caller handles nothing (the next service does), so that Wait never misses a turn end begun after it.
func (j *Judging) Enter(todo string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stopped {
		return false
	}
	if j.n == nil {
		j.n = map[string]int{}
	}
	j.n[todo]++
	return true
}

// Go runs f on a goroutine of its own, counted as a turn end of task todo being handled (Enter), unless Stop was
// called: then it runs nothing and says false.
func (j *Judging) Go(todo string, f func()) bool {
	if !j.Enter(todo) {
		return false
	}
	go func() {
		defer j.Add(todo, -1)
		f()
	}()
	return true
}

// Has says whether a turn end of task todo is being handled.
func (j *Judging) Has(todo string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.n[todo] > 0
}

// Wait returns once no turn end is being handled.
func (j *Judging) Wait() {
	j.mu.Lock()
	if len(j.n) == 0 {
		j.mu.Unlock()
		return
	}
	if j.idle == nil {
		j.idle = make(chan struct{})
	}
	idle := j.idle
	j.mu.Unlock()
	<-idle
}
