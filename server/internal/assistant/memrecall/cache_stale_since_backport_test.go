package memrecall

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// TestBatchCacheStaleSinceSurvivesHealthyAgeAndClearsAfterOutage pins the distinction
// between goodAt (the last successful read) and staleSince (the first failed read of the
// current outage). A batch may have been healthy for longer than CacheStaleMax when its
// generation changes; that first failure must still retain it. Only an outage longer than
// CacheStaleMax clears it, and the first healthy replacement (including an empty batch)
// takes effect immediately.
func TestBatchCacheStaleSinceSurvivesHealthyAgeAndClearsAfterOutage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 8, 40, 0, 0, time.UTC)
	gen := uint64(1)
	batch := []string{"standing:rule-keep", "standing:rule-revoke"}
	failed := false
	var reads atomic.Int64

	c := NewBatchCache(
		func(context.Context) ([]string, bool) {
			reads.Add(1)
			return slices.Clone(batch), failed
		},
		func() uint64 { return gen },
		func(b []string) bool { return len(b) > 0 },
		func() time.Time { return now },
	)

	refresh := func() {
		t.Helper()
		_ = c.Cached(ctx)
		if err := c.Wait(ctx); err != nil {
			t.Fatalf("wait for cache read: %v", err)
		}
	}

	if got, err := c.Get(ctx, time.Second, context.DeadlineExceeded); err != nil || !slices.Equal(got, batch) {
		t.Fatalf("initial prime = %v, %v", got, err)
	}
	goodAt := now

	// Let the good batch age past CacheStaleMax without a refresh, then switch generation
	// and fail its first read. Retention must be measured from this failure, not goodAt.
	now = now.Add(CacheStaleMax + time.Minute)
	firstFailureAt := now
	gen = 2
	batch = nil
	failed = true
	before := reads.Load()
	if during := c.Cached(ctx); !slices.Equal(during, []string{"standing:rule-keep", "standing:rule-revoke"}) {
		t.Fatalf("Cached during first generation read = %v, want the previous non-empty batch", during)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("wait for first generation failure: %v", err)
	}
	if reads.Load() != before+1 {
		t.Fatalf("first generation read count = %d, want one new read", reads.Load()-before)
	}
	if got := c.Cached(ctx); !slices.Equal(got, []string{"standing:rule-keep", "standing:rule-revoke"}) {
		t.Fatalf("Cached after first failure = %v, want retained batch", got)
	}
	c.mu.Lock()
	gotGoodAt, gotStaleSince := c.goodAt, c.staleSince
	c.mu.Unlock()
	if !gotGoodAt.Equal(goodAt) {
		t.Fatalf("goodAt = %v, want unchanged last-success time %v", gotGoodAt, goodAt)
	}
	if !gotStaleSince.Equal(firstFailureAt) {
		t.Fatalf("staleSince = %v, want first failure at %v", gotStaleSince, firstFailureAt)
	}
	if now.Sub(gotGoodAt) <= CacheStaleMax {
		t.Fatal("test setup did not age goodAt beyond CacheStaleMax")
	}

	// Continuous failure beyond CacheStaleMax clears the old batch.
	now = now.Add(CacheStaleMax + time.Second)
	before = reads.Load()
	refresh()
	if reads.Load() != before+1 {
		t.Fatalf("outage expiry read count = %d, want one new read", reads.Load()-before)
	}
	if got := c.Cached(ctx); len(got) != 0 {
		t.Fatalf("Cached after CacheStaleMax of failures = %v, want empty", got)
	}

	// A healthy read with one revoked rule replaces the old list immediately.
	// Advance past the largest failure backoff so the recovery read is due.
	now = now.Add(CacheFresh + time.Second)
	batch = []string{"standing:rule-keep"}
	failed = false
	before = reads.Load()
	refresh()
	if reads.Load() != before+1 {
		t.Fatalf("recovery read count = %d, want one new read", reads.Load()-before)
	}
	if got := c.Cached(ctx); !slices.Equal(got, []string{"standing:rule-keep"}) {
		t.Fatalf("Cached after recovery = %v, want only the still-active rule", got)
	}

	// A healthy empty batch (all rules revoked or the source disabled) also replaces immediately.
	now = now.Add(CacheFresh + time.Second)
	batch = nil
	before = reads.Load()
	refresh()
	if reads.Load() != before+1 {
		t.Fatalf("empty recovery read count = %d, want one new read", reads.Load()-before)
	}
	if got := c.Cached(ctx); len(got) != 0 {
		t.Fatalf("Cached after healthy empty read = %v, want empty", got)
	}
}
