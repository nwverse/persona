package sessioncache

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchRetryRecoversAfterTransientFailureAndDeduplicates(t *testing.T) {
	var r WatchRetry
	gate := make(chan struct{}, 4)
	r.Configure(
		[]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		func(ctx context.Context, done <-chan struct{}, _ time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-done:
				return context.Canceled
			case <-gate:
				return nil
			}
		},
	)

	var attempts atomic.Int32
	recovered := make(chan struct{})
	if !r.Schedule("conv-watch-1", nil, func(_ context.Context) bool {
		if attempts.Add(1) < 2 {
			return false
		}
		close(recovered)
		return true
	}) {
		t.Fatal("first Schedule must start retry loop")
	}

	// Duplicate schedule for the same session must be deduplicated while active.
	if r.Schedule("conv-watch-1", nil, func(_ context.Context) bool { return true }) {
		t.Fatal("duplicate Schedule must return false while retry is active")
	}

	gate <- struct{}{}
	gate <- struct{}{}

	select {
	case <-recovered:
	case <-time.After(5 * time.Second):
		t.Fatal("watch retry did not recover")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}

	// Once recovered, the session slot is released so a future failure can schedule again.
	done := make(chan struct{})
	secondRun := make(chan struct{})
	for {
		if r.Schedule("conv-watch-1", done, func(_ context.Context) bool {
			close(secondRun)
			return true
		}) {
			break
		}
		select {
		case <-time.After(5 * time.Second):
			t.Fatal("active slot was never released after recovery")
		default:
			runtime.Gosched()
		}
	}
	gate <- struct{}{}
	select {
	case <-secondRun:
	case <-time.After(5 * time.Second):
		t.Fatal("second retry cycle did not run")
	}
}

func TestWatchRetryCancelsImmediatelyWhenDoneCloses(t *testing.T) {
	var r WatchRetry
	enteredWait := make(chan struct{})
	r.Configure(
		[]time.Duration{time.Hour},
		func(ctx context.Context, done <-chan struct{}, _ time.Duration) error {
			close(enteredWait)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-done:
				return context.Canceled
			}
		},
	)

	done := make(chan struct{})
	var called atomic.Int32
	if !r.Schedule("conv-watch-cancel", done, func(_ context.Context) bool {
		called.Add(1)
		return true
	}) {
		t.Fatal("Schedule must return true")
	}

	select {
	case <-enteredWait:
	case <-time.After(5 * time.Second):
		t.Fatal("retry loop did not enter wait")
	}
	close(done)

	// Confirm the goroutine exits cleanly and frees the session key without running attempt.
	restarted := make(chan struct{})
	r.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil })
	deadline := time.After(5 * time.Second)
	for {
		if r.Schedule("conv-watch-cancel", nil, func(_ context.Context) bool {
			close(restarted)
			return true
		}) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("cancelled retry did not release session slot")
		default:
			runtime.Gosched()
		}
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("restarted retry did not finish")
	}
	if got := called.Load(); got != 0 {
		t.Fatalf("cancelled retry ran attempt %d times, want 0", got)
	}
}

func TestWatchRetryStopsAfterBoundedExhaustion(t *testing.T) {
	var r WatchRetry
	r.Configure(
		[]time.Duration{0, 0, 0},
		func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil },
	)

	var attempts atomic.Int32
	allTried := make(chan struct{})
	if !r.Schedule("conv-watch-exhaust", nil, func(_ context.Context) bool {
		if attempts.Add(1) == 3 {
			close(allTried)
		}
		return false
	}) {
		t.Fatal("Schedule must return true")
	}

	select {
	case <-allTried:
	case <-time.After(5 * time.Second):
		t.Fatal("bounded retry did not reach attempt 3")
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	// Verify the active slot is cleaned up after exhaustion.
	reused := make(chan struct{})
	deadline := time.After(5 * time.Second)
	for {
		if r.Schedule("conv-watch-exhaust", nil, func(_ context.Context) bool {
			close(reused)
			return true
		}) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("exhausted retry did not release session slot")
		default:
			runtime.Gosched()
		}
	}
	select {
	case <-reused:
	case <-time.After(5 * time.Second):
		t.Fatal("post-exhaustion retry did not run")
	}
}
