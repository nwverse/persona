package sessioncache

import (
	"context"
	"sync"
	"time"
)

// DefaultWatchRetryDelays bounds background session.watch recovery attempts
// after a transient RPC failure while subscribers remain attached.
var DefaultWatchRetryDelays = []time.Duration{
	500 * time.Millisecond,
	1500 * time.Millisecond,
	3500 * time.Millisecond,
}

// WatchRetry deduplicates bounded background recovery loops per session ID so a
// transient session.watch RPC failure does not leave active subscribers without
// live updates. Its zero value is ready to use.
type WatchRetry struct {
	mu     sync.Mutex
	active map[string]struct{}
	delays []time.Duration
	wait   func(context.Context, <-chan struct{}, time.Duration) error
}

// Configure overrides retry delays and wait behavior for deterministic tests.
func (r *WatchRetry) Configure(delays []time.Duration, wait func(context.Context, <-chan struct{}, time.Duration) error) {
	r.mu.Lock()
	r.delays = delays
	r.wait = wait
	r.mu.Unlock()
}

// Schedule starts at most one bounded background retry loop for session id.
// attempt runs after each backoff step and returns true once the watch has
// recovered or is no longer needed (for example, no subscribers remain or the
// machine went offline). Closing done cancels pending waits immediately.
func (r *WatchRetry) Schedule(id string, done <-chan struct{}, attempt func(context.Context) bool) bool {
	if r == nil || id == "" || attempt == nil {
		return false
	}
	r.mu.Lock()
	if r.active == nil {
		r.active = map[string]struct{}{}
	}
	if _, exists := r.active[id]; exists {
		r.mu.Unlock()
		return false
	}
	r.active[id] = struct{}{}
	delays := r.delays
	if delays == nil {
		delays = DefaultWatchRetryDelays
	}
	wait := r.wait
	if wait == nil {
		wait = waitDone
	}
	r.mu.Unlock()

	go func() {
		defer func() {
			r.mu.Lock()
			delete(r.active, id)
			r.mu.Unlock()
		}()
		ctx := context.Background()
		for _, d := range delays {
			if wait(ctx, done, d) != nil {
				return
			}
			if attempt(ctx) {
				return
			}
		}
	}()
	return true
}

func waitContext(ctx context.Context, d time.Duration) error {
	return waitDone(ctx, nil, d)
}

func waitDone(ctx context.Context, done <-chan struct{}, d time.Duration) error {
	if d <= 0 {
		select {
		case <-done:
			return context.Canceled
		default:
			return ctx.Err()
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return context.Canceled
	case <-t.C:
		return nil
	}
}
