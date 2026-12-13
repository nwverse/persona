package memrecall

import (
	"context"
	"sync"
	"time"
)

// BatchCache caches the merged batch of a generation-versioned memory source with
// stale-while-revalidate retention on same-generation failures (up to CacheStaleMax)
// and bounded exponential retry backoff (10s -> 20s -> 30s).
// All fields are unexported; construct with NewBatchCache.
type BatchCache[T any] struct {
	read     func(context.Context) (T, bool)
	gen      func() uint64
	nonEmpty func(T) bool
	now      func() time.Time

	mu             sync.Mutex
	at             time.Time
	goodAt         time.Time
	lastGen        uint64
	inv            uint64
	lastInv        uint64
	failed         bool
	failures       int
	batch          T
	reading        chan struct{}
	pendingRefresh bool
}

// NewBatchCache constructs a BatchCache. read returns the batch and whether any source
// failed; gen returns the current source configuration generation; nonEmpty reports
// whether a batch holds entries worth retaining stale; now overrides time.Now when non-nil.
func NewBatchCache[T any](
	read func(context.Context) (T, bool),
	gen func() uint64,
	nonEmpty func(T) bool,
	now func() time.Time,
) *BatchCache[T] {
	if now == nil {
		now = time.Now
	}
	return &BatchCache[T]{
		read:     read,
		gen:      gen,
		nonEmpty: nonEmpty,
		now:      now,
	}
}

// Get returns the current generation's batch immediately when one is cached (starting a
// background refresh if stale), or waits up to wait for the current generation's read.
// If wait elapses before a batch for the current generation arrives, Get returns errSlow.
func (c *BatchCache[T]) Get(ctx context.Context, wait time.Duration, errSlow error) (T, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		b, have, reading := c.current(ctx)
		if have {
			return b, nil
		}
		select {
		case <-reading:
		case <-timer.C:
			var zero T
			return zero, errSlow
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
}

// Cached returns the current generation's batch without waiting, starting a background
// refresh when needed.
func (c *BatchCache[T]) Cached(ctx context.Context) T {
	b, _, _ := c.current(ctx)
	return b
}

// Invalidate marks the current cached batch stale immediately without waiting for the
// periodic CacheFresh (60s) window or failure backoff to expire. The next Get or Cached
// call triggers a fresh read.
func (c *BatchCache[T]) Invalidate() {
	c.mu.Lock()
	c.inv++
	c.mu.Unlock()
}

// NotifyChange invalidates the cached batch and non-blockingly kicks off a background
// refresh immediately. Multiple notifications arriving while a refresh is already in
// flight coalesce into a single follow-up read after the in-flight read completes.
func (c *BatchCache[T]) NotifyChange(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	c.inv++
	if c.reading != nil {
		c.pendingRefresh = true
		c.mu.Unlock()
		return
	}
	gen, inv := c.gen(), c.inv
	done := make(chan struct{})
	c.reading = done
	c.mu.Unlock()
	go c.runRead(context.WithoutCancel(ctx), gen, inv, done)
}

// Wait blocks until any in-flight background refresh (including a coalesced follow-up
// refresh triggered by NotifyChange) finishes or ctx is canceled.
func (c *BatchCache[T]) Wait(ctx context.Context) error {
	for {
		c.mu.Lock()
		reading := c.reading
		c.mu.Unlock()
		if reading == nil {
			return nil
		}
		select {
		case <-reading:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Failures reports the current consecutive failure count.
func (c *BatchCache[T]) Failures() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failures
}

func (c *BatchCache[T]) current(ctx context.Context) (T, bool, chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, gen := c.now(), c.gen()
	if CacheStaleExpired(c.failed, c.goodAt, now) {
		var zero T
		c.batch, c.goodAt = zero, time.Time{}
	}
	fresh := CacheRefreshWindow(c.failed, c.failures)
	have := !c.at.IsZero() && c.lastGen == gen && c.lastInv == c.inv
	if have && now.Sub(c.at) < fresh {
		return c.batch, true, nil
	}
	if c.reading == nil {
		c.reading = make(chan struct{})
		// The read is shared and outlives its caller (each source call has its own timeout).
		go c.runRead(context.WithoutCancel(ctx), gen, c.inv, c.reading)
	}
	if have {
		return c.batch, true, c.reading
	}
	var zero T
	return zero, false, c.reading
}

func (c *BatchCache[T]) runRead(ctx context.Context, gen, inv uint64, done chan struct{}) {
	b, failed := c.read(ctx)
	c.mu.Lock()
	now := c.now()
	sameGen := !c.at.IsZero() && c.lastGen == gen
	switch {
	case !failed:
		c.batch, c.failed, c.failures, c.goodAt = b, false, 0, now
	case CacheShouldKeepStale(sameGen, c.nonEmpty != nil && c.nonEmpty(c.batch), c.goodAt, now):
		c.failed = true
		c.failures++
	default:
		if sameGen {
			c.failures++
			if !c.goodAt.IsZero() && now.Sub(c.goodAt) > CacheStaleMax {
				var zero T
				b = zero
			}
		} else {
			c.failures = 1
		}
		c.batch, c.failed, c.goodAt = b, true, time.Time{}
	}
	c.at, c.lastGen, c.lastInv = now, gen, inv
	var nextDone chan struct{}
	var nextGen, nextInv uint64
	if c.pendingRefresh {
		c.pendingRefresh = false
		nextGen, nextInv = c.gen(), c.inv
		nextDone = make(chan struct{})
		c.reading = nextDone
	} else {
		c.reading = nil
	}
	c.mu.Unlock()
	close(done)
	if nextDone != nil {
		go c.runRead(ctx, nextGen, nextInv, nextDone)
	}
}
