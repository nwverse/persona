package roundbind

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Judging counts, by task, the turn ends being handled (a receipt and the judgment after it), so that the sweep leaves
// them alone, and so that a service that stops waits until none is (Wait); once it is stopped for good (Stop), a
// judgment that ends applies nothing: it must not write after the next service has read the store. Work begun with
// Track or Go, or given a context by Ctx or Detach, has a context that Stop ends before it returns, so that whatever it
// would write or ask a model after the stop fails before it is sent. Its lock is a leaf. The zero value is ready to use.
type Judging struct {
	mu      sync.Mutex
	n       map[string]int
	idle    chan struct{} // closed once none is handled (Wait)
	stopped bool
	done    chan struct{}                      // closed by Stop (Done)
	ends    map[uint64]context.CancelCauseFunc // the contexts given out and not released yet: Stop ends them
	last    uint64
}

// ErrStopped is the cause of the end of a context Stop ended (context.Cause).
var ErrStopped = errors.New("stopped for good: the next service takes it up")

// Stop says that no judgment ending from now on is applied (Stopped), ends the waits on Done, and ends every context
// given out, before it returns: none of them is any use after it.
func (j *Judging) Stop() {
	j.mu.Lock()
	if !j.stopped && j.done != nil {
		close(j.done)
	}
	j.stopped = true
	ends := j.ends
	j.ends = nil
	j.mu.Unlock()
	for _, end := range ends {
		end(ErrStopped)
	}
}

// Ctx is ctx that Stop ends as well, at once (and ended already once Stop was called); release lets it go, and is
// called once its work is done.
func (j *Judging) Ctx(ctx context.Context) (_ context.Context, release func()) {
	ctx, end := context.WithCancelCause(ctx)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stopped {
		end(ErrStopped)
		return ctx, func() {}
	}
	if j.ends == nil {
		j.ends = map[uint64]context.CancelCauseFunc{}
	}
	j.last++
	id := j.last
	j.ends[id] = end
	return ctx, func() {
		j.mu.Lock()
		delete(j.ends, id)
		j.mu.Unlock()
		end(context.Canceled)
	}
}

// Detach is Ctx of ctx's values without its end, for at most d: for work that outlasts its caller, never a stop.
func (j *Judging) Detach(ctx context.Context, d time.Duration) (_ context.Context, release func()) {
	ctx, let := j.Ctx(context.WithoutCancel(ctx))
	ctx, cancel := context.WithTimeout(ctx, d)
	return ctx, func() { cancel(); let() }
}

// Track is Enter with a context of Ctx: leave ends the count and the context. ok false: stopped, nothing is counted,
// and the caller handles nothing (the next service does).
func (j *Judging) Track(ctx context.Context, todo string) (_ context.Context, leave func(), ok bool) {
	if !j.Enter(todo) {
		return ctx, func() {}, false
	}
	ctx, release := j.Ctx(ctx)
	return ctx, func() { release(); j.Add(todo, -1) }, true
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

// Write is the gate of every store write of task supervision: once Stop was called it writes nothing and says
// ErrStopped, whatever ctx the caller has. Until then write runs counted, so that Wait waits for it: a write begun
// before the stop lands before the drain ends (half of a change is never left for the next service), none after it.
// ctx is the caller's: a path that must not outlast the stop has one from Track, Go, Ctx or Detach.
func (j *Judging) Write(ctx context.Context, write func(context.Context) error) error {
	if !j.Enter("") {
		return ErrStopped
	}
	defer j.Add("", -1)
	return write(ctx)
}

// Go runs f on a goroutine of its own, counted as a turn end of task todo being handled, with ctx as Track gives it,
// unless Stop was called: then it runs nothing and says false.
func (j *Judging) Go(ctx context.Context, todo string, f func(context.Context)) bool {
	ctx, leave, ok := j.Track(ctx, todo)
	if !ok {
		return false
	}
	go func() {
		defer leave()
		f(ctx)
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
