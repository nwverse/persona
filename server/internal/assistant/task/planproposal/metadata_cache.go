package planproposal

import (
	"context"
	"sync"
	"time"
)

const (
	// DirectoryTTL bounds reuse of structural directory/repository metadata across placement, plan, start, and admission.
	DirectoryTTL           = 10 * time.Second
	taskDirCacheMaxEntries = 256
)

type taskCacheEntry[T any] struct {
	val T
	exp time.Time
}

type taskCacheFlight[T any] struct {
	done     chan struct{}
	waiters  int
	cancel   context.CancelFunc
	cacheKey string
	val      T
	err      error
}

// MetadataCache coalesces concurrent identical node metadata RPCs and caches bounded positive answers for DirectoryTTL.
// Errors and uncacheable results are never stored. Canceling one waiter does not abort a flight shared with live peers,
// while canceling the final waiter aborts the underlying RPC promptly.
type MetadataCache[T any] struct {
	mu       sync.Mutex
	entries  map[string]taskCacheEntry[T]
	inFlight map[string]*taskCacheFlight[T]
}

func (c *MetadataCache[T]) putLocked(now time.Time, key string, val T, aliases func(T) []string) {
	c.putAtLocked(now, now.Add(DirectoryTTL), key, val, aliases)
}

func (c *MetadataCache[T]) putAtLocked(now, exp time.Time, key string, val T, aliases func(T) []string) {
	if c.entries == nil {
		c.entries = map[string]taskCacheEntry[T]{}
	}
	keys := []string{key}
	if aliases != nil {
		for _, alias := range aliases(val) {
			if alias != "" && alias != key {
				keys = append(keys, alias)
			}
		}
	}
	if len(c.entries)+len(keys) > taskDirCacheMaxEntries {
		for k, e := range c.entries {
			if !now.Before(e.exp) {
				delete(c.entries, k)
			}
		}
		if len(c.entries)+len(keys) > taskDirCacheMaxEntries {
			clear(c.entries)
		}
	}
	for _, k := range keys {
		c.entries[k] = taskCacheEntry[T]{val: val, exp: exp}
	}
}

func (c *MetadataCache[T]) GetOrFetch(
	ctx context.Context,
	now func() time.Time,
	flightKey, cacheKey string,
	timeout time.Duration,
	cacheable func(T) bool,
	aliases func(T) []string,
	fetch func(context.Context) (T, error),
) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	ts := now()
	c.mu.Lock()
	if cacheKey != "" {
		if e, ok := c.entries[cacheKey]; ok {
			if ts.Before(e.exp) {
				c.mu.Unlock()
				return e.val, nil
			}
			delete(c.entries, cacheKey)
		}
	}
	f, joined := c.inFlight[flightKey]
	if joined {
		f.waiters++
		c.mu.Unlock()
	} else {
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		f = &taskCacheFlight[T]{done: make(chan struct{}), waiters: 1, cancel: cancel, cacheKey: cacheKey}
		if c.inFlight == nil {
			c.inFlight = map[string]*taskCacheFlight[T]{}
		}
		c.inFlight[flightKey] = f
		c.mu.Unlock()
		go func() {
			defer cancel()
			val, err := fetch(callCtx)
			cancel()
			c.mu.Lock()
			f.val, f.err = val, err
			if err == nil && cacheKey != "" && (cacheable == nil || cacheable(val)) {
				c.putLocked(now(), cacheKey, val, aliases)
			}
			if c.inFlight[flightKey] == f {
				delete(c.inFlight, flightKey)
			}
			c.mu.Unlock()
			close(f.done)
		}()
	}

	select {
	case <-f.done:
		if f.err == nil && cacheKey != "" && cacheKey != f.cacheKey && (cacheable == nil || cacheable(f.val)) {
			c.mu.Lock()
			c.putLocked(now(), cacheKey, f.val, aliases)
			c.mu.Unlock()
		}
		return f.val, f.err
	case <-ctx.Done():
		c.mu.Lock()
		f.waiters--
		last := f.waiters == 0
		if last && c.inFlight[flightKey] == f {
			delete(c.inFlight, flightKey)
		}
		cancel := f.cancel
		c.mu.Unlock()
		if last {
			cancel()
		}
		return zero, ctx.Err()
	}
}

func (c *MetadataCache[T]) Alias(now time.Time, srcKey, aliasKey string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	src, ok := c.entries[srcKey]
	if ok && now.Before(src.exp) {
		c.putAtLocked(now, src.exp, aliasKey, src.val, nil)
	}
}

func (c *MetadataCache[T]) Lookup(now time.Time, key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	return entry.val, ok && (entry.exp.IsZero() || !now.After(entry.exp))
}

func (c *MetadataCache[T]) Waiters(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f := c.inFlight[key]; f != nil {
		return f.waiters
	}
	return 0
}
