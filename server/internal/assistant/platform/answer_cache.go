package platform

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	// AnswerTTL is how long an AnswerCache keeps an answer. It bounds the reuse of structural directory and repository
	// metadata across a task's placement, plan, start and admission.
	AnswerTTL  = 10 * time.Second
	maxAnswers = 256
)

type cachedAnswer[T any] struct {
	val T
	exp time.Time
}

type answerFlight[T any] struct {
	done     chan struct{}
	waiters  int
	cancel   context.CancelFunc
	cacheKey string
	val      T
	age      time.Duration // how old the answer was when it came: a check's question may have been answered before
	err      error
}

// AnswerCache coalesces concurrent identical node metadata RPCs and caches bounded positive answers for AnswerTTL.
// Errors and uncacheable results are never stored. Canceling one waiter does not abort a flight shared with live peers,
// while canceling the final waiter aborts the underlying RPC promptly.
type AnswerCache[T any] struct {
	mu       sync.Mutex
	entries  map[string]cachedAnswer[T]
	inFlight map[string]*answerFlight[T]
}

// putLocked keeps val, which is age old, until it is AnswerTTL old.
func (c *AnswerCache[T]) putLocked(now time.Time, age time.Duration, key string, val T, aliases func(T) []string) {
	if age < AnswerTTL {
		c.putAtLocked(now, now.Add(AnswerTTL-age), key, val, aliases)
	}
}

// Renew keeps val, which has just come, as key's answer in place of the one before.
func (c *AnswerCache[T]) Renew(now time.Time, key string, val T, aliases func(T) []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(now, 0, key, val, aliases)
}

func (c *AnswerCache[T]) putAtLocked(now, exp time.Time, key string, val T, aliases func(T) []string) {
	if c.entries == nil {
		c.entries = map[string]cachedAnswer[T]{}
	}
	keys := []string{key}
	if aliases != nil {
		for _, alias := range aliases(val) {
			if alias != "" && alias != key {
				keys = append(keys, alias)
			}
		}
	}
	if len(c.entries)+len(keys) > maxAnswers {
		for k, e := range c.entries {
			if !now.Before(e.exp) {
				delete(c.entries, k)
			}
		}
		if len(c.entries)+len(keys) > maxAnswers {
			clear(c.entries)
		}
	}
	for _, k := range keys {
		c.entries[k] = cachedAnswer[T]{val: val, exp: exp}
	}
}

// GetOrFetch is cacheKey's answer: the kept one, that of the fetch under flightKey on its way, or a new fetch's, which
// takes at most timeout. flightKey starts with the computer, then a NUL. aliases are more keys that an answer stands for. A check of a Start card waits for it no longer
// than its time (InTime).
func (c *AnswerCache[T]) GetOrFetch(
	ctx context.Context,
	now func() time.Time,
	flightKey, cacheKey string,
	timeout time.Duration,
	cacheable func(T) bool,
	aliases func(T) []string,
	fetch func(context.Context) (T, error),
) (val T, err error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	machine, _, _ := strings.Cut(flightKey, "\x00")
	ctx, stop := InTime(ctx, machine)
	defer stop()
	defer func() { Waited(ctx, machine, err) }()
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
	if err := ctx.Err(); err != nil { // no time to wait for it
		c.mu.Unlock()
		return zero, err
	}
	f, joined := c.inFlight[flightKey]
	if joined {
		f.waiters++
		c.mu.Unlock()
	} else {
		callCtx, cancel := context.WithTimeout(Unhurried(context.WithoutCancel(ctx)), timeout)
		f = &answerFlight[T]{done: make(chan struct{}), waiters: 1, cancel: cancel, cacheKey: cacheKey}
		if c.inFlight == nil {
			c.inFlight = map[string]*answerFlight[T]{}
		}
		c.inFlight[flightKey] = f
		c.mu.Unlock()
		go func() {
			defer cancel()
			var age time.Duration
			val, err := fetch(context.WithValue(callCtx, ageKey{}, &age))
			cancel()
			c.mu.Lock()
			f.val, f.age, f.err = val, age, err
			if err == nil && cacheKey != "" && (cacheable == nil || cacheable(val)) {
				c.putLocked(now(), age, cacheKey, val, aliases)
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
			c.putLocked(now(), f.age, cacheKey, f.val, aliases)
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

// Kept is key's answer while it is fresh.
func (c *AnswerCache[T]) Kept(now time.Time, key string) (val T, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.exp) {
		return val, false
	}
	return entry.val, true
}

// Since is when key's answer came, while it is fresh.
func (c *AnswerCache[T]) Since(now time.Time, key string) (at time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.exp) {
		return time.Time{}, false
	}
	return entry.exp.Add(-AnswerTTL), true
}

// Alias records alias under key's kept answer, without extending its time.
func (c *AnswerCache[T]) Alias(now time.Time, key, alias string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[key]; ok && now.Before(entry.exp) {
		c.putAtLocked(now, entry.exp, alias, entry.val, nil)
	}
}

// Waiting is how many wait for the fetch under flightKey (tests).
func (c *AnswerCache[T]) Waiting(flightKey string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f := c.inFlight[flightKey]; f != nil {
		return f.waiters
	}
	return 0
}
