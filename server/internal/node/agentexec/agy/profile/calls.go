package profile

import (
	"context"
	"sync"
)

// Calls tracks in-flight account profile calls so disabling or draining a
// profile can cancel them and wait for their workers to stop. It owns its own
// lock; the node only keeps the zero-value handle.
type Calls struct {
	mu    sync.Mutex
	calls map[string]map[chan struct{}]context.CancelFunc
}

// Track registers a call for profile id and returns the cancellable context
// plus a cleanup that unregisters it and closes its done channel.
func (c *Calls) Track(ctx context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	c.mu.Lock()
	if c.calls == nil {
		c.calls = make(map[string]map[chan struct{}]context.CancelFunc)
	}
	if c.calls[id] == nil {
		c.calls[id] = make(map[chan struct{}]context.CancelFunc)
	}
	c.calls[id][done] = cancel
	c.mu.Unlock()
	return ctx, func() {
		cancel()
		c.mu.Lock()
		if set := c.calls[id]; set != nil {
			delete(set, done)
			if len(set) == 0 {
				delete(c.calls, id)
			}
		}
		c.mu.Unlock()
		close(done)
	}
}

// Cancel cancels every pending call for id while holding the owner lock and
// returns their completion channels; callers wait outside the lock.
func (c *Calls) Cancel(id string) []<-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	var pending []<-chan struct{}
	for done, stop := range c.calls[id] {
		stop()
		pending = append(pending, done)
	}
	return pending
}
