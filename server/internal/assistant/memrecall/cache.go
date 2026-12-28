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
	read         func(context.Context) (T, bool)
	gen          func() uint64
	nonEmpty     func(T) bool
	now          func() time.Time
	guardCommits bool

	mu             sync.Mutex
	at             time.Time
	goodAt         time.Time
	// staleSince is the first failed read after the last good batch. It is deliberately
	// separate from goodAt: a batch may have stayed healthy for longer than CacheStaleMax
	// before its first generation-switch or refresh failure.
	staleSince     time.Time
	lastGen        uint64
	inv            uint64
	lastInv        uint64
	failed         bool
	failures       int
	batch          T
	reading        chan struct{}
	pendingRefresh bool
	pendingCtx     context.Context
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
		read:         read,
		gen:          gen,
		nonEmpty:     nonEmpty,
		now:          now,
		guardCommits: cacheCommitGuardEnabled(),
	}
}

// Get returns the current generation's batch immediately when one is cached and not
// invalidated (starting a background refresh if stale), or waits up to wait for the
// current generation's / post-invalidation read. If wait elapses before the read arrives,
// Get returns errSlow.
func (c *BatchCache[T]) Get(ctx context.Context, wait time.Duration, errSlow error) (T, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		b, have, reading := c.current(ctx, true)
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

// Cached returns the cached batch without waiting, starting a background refresh
// when needed. During a live invalidation or configuration generation refresh
// (such as extension settings change or upgrade), Cached continues returning the
// last non-expired non-empty batch (stale-while-revalidate) until a new successful
// read arrives so prompt assembly never drops standing memory mid-reload.
func (c *BatchCache[T]) Cached(ctx context.Context) T {
	b, _, _ := c.current(ctx, false)
	return b
}

// Healthy reports whether the cache has committed a non-failing read for the current generation.
func (c *BatchCache[T]) Healthy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.at.IsZero() && !c.failed && c.lastGen == c.gen()
}

// Invalidate marks the current cached batch stale immediately without waiting for the
// periodic CacheFresh (60s) window or failure backoff to expire. The next Get waits for
// a fresh read; Cached continues serving same-generation stale-while-revalidate data
// while triggering the background refresh.
func (c *BatchCache[T]) Invalidate() {
	c.mu.Lock()
	c.inv++
	c.mu.Unlock()
}

// NotifyChange invalidates the cached batch and non-blockingly kicks off a background
// refresh immediately using ctx (typically a long-lived runtime context so shutdown
// cancels the push refresh promptly). Multiple notifications arriving while a refresh is
// already in flight coalesce into a single follow-up read after the in-flight read ends.
func (c *BatchCache[T]) NotifyChange(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	c.mu.Lock()
	c.inv++
	if c.reading != nil {
		c.pendingRefresh = true
		c.pendingCtx = ctx
		c.mu.Unlock()
		return
	}
	gen, inv := c.gen(), c.inv
	done := make(chan struct{})
	c.reading = done
	c.mu.Unlock()
	go c.runRead(ctx, gen, inv, done)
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

func (c *BatchCache[T]) current(ctx context.Context, requireFreshInv bool) (T, bool, chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, gen := c.now(), c.gen()
	if CacheStaleExpired(c.failed, c.staleSince, now) {
		var zero T
		c.batch, c.goodAt, c.staleSince = zero, time.Time{}, time.Time{}
	}
	if !requireFreshInv {
		recordCacheHealth(ctx, !c.at.IsZero() && !c.failed && c.lastGen == gen)
	}
	fresh := CacheRefreshWindow(c.failed, c.failures)
	sameGen := !c.at.IsZero() && c.lastGen == gen
	invFresh := c.lastInv == c.inv
	if sameGen && invFresh && now.Sub(c.at) < fresh {
		return c.batch, true, nil
	}
	if c.reading == nil {
		c.reading = make(chan struct{})
		// Request-triggered reads are shared and outlive their caller (each source call has its own timeout).
		go c.runRead(context.WithoutCancel(ctx), gen, c.inv, c.reading)
	}
	if !requireFreshInv && !c.goodAt.IsZero() && (c.nonEmpty == nil || c.nonEmpty(c.batch)) {
		return c.batch, true, c.reading
	}
	if sameGen && (!requireFreshInv || invFresh) {
		return c.batch, true, c.reading
	}
	var zero T
	return zero, false, c.reading
}

func (c *BatchCache[T]) runRead(ctx context.Context, gen, inv uint64, done chan struct{}) {
	token := captureCacheReadToken(gen, inv)
	b, failed := c.read(ctx)
	c.mu.Lock()
	if c.guardCommits && c.cacheReadTokenChangedLocked(token) {
		nextCtx, nextToken, nextDone := c.rescheduleStaleReadLocked(ctx)
		c.mu.Unlock()
		close(done)
		if nextDone != nil {
			go c.runRead(nextCtx, nextToken.generation, nextToken.invalidation, nextDone)
		}
		return
	}
	now := c.now()
	sameGen := !c.at.IsZero() && c.lastGen == gen
	switch {
	case !failed:
		// A healthy read, including a confirmed empty batch, replaces the old batch immediately.
		c.batch, c.failed, c.failures, c.goodAt, c.staleSince = b, false, 0, now, time.Time{}
	default:
		if c.staleSince.IsZero() && !c.goodAt.IsZero() {
			c.staleSince = now
		}
		if sameGen {
			c.failures++
		} else {
			c.failures = 1
		}
		if CacheShouldKeepStale(sameGen, c.nonEmpty != nil && c.nonEmpty(c.batch), c.staleSince, now) {
			c.failed = true
			break
		}
		var zero T
		c.batch, c.failed, c.goodAt, c.staleSince = zero, true, time.Time{}, time.Time{}
	}
	c.at, c.lastGen, c.lastInv = now, gen, inv
	var nextDone chan struct{}
	var nextGen, nextInv uint64
	var nextCtx context.Context
	if c.pendingRefresh {
		nextCtx = c.pendingCtx
		if nextCtx == nil {
			nextCtx = ctx
		}
		c.pendingRefresh = false
		c.pendingCtx = nil
		if nextCtx.Err() == nil {
			nextGen, nextInv = c.gen(), c.inv
			nextDone = make(chan struct{})
			c.reading = nextDone
		} else {
			c.reading = nil
		}
	} else {
		c.reading = nil
	}
	c.mu.Unlock()
	close(done)
	if nextDone != nil {
		go c.runRead(nextCtx, nextGen, nextInv, nextDone)
	}
}
