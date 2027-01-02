package sessioncache

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A destination whose bus never takes the write does not hold up the caller: Offer returns at once, the queue keeps
// at most hintQueueDepth hints and drops the rest, and each send gives up after hintSendWait.
func TestHintsOfferNeverWaitsForAStuckDestination(t *testing.T) {
	oldDepth, oldWait := hintQueueDepth, hintSendWait
	hintQueueDepth, hintSendWait = 4, 50*time.Millisecond
	t.Cleanup(func() { hintQueueDepth, hintSendWait = oldDepth, oldWait })
	var s Hints
	var sent atomic.Int32
	stuck := func(ctx context.Context) error {
		sent.Add(1)
		<-ctx.Done() // the bus writer never frees up
		return ctx.Err()
	}
	start := time.Now()
	accepted := 0
	for range 20 {
		if s.Offer("assistant", stuck) {
			accepted++
		}
	}
	if took := time.Since(start); took > 20*time.Millisecond {
		t.Fatalf("20 offers took %s, want them to return at once", took)
	}
	// One send may already have left the queue, so up to depth+1 are accepted.
	if accepted < hintQueueDepth || accepted > hintQueueDepth+1 {
		t.Fatalf("accepted %d hints, want %d or %d", accepted, hintQueueDepth, hintQueueDepth+1)
	}
	if got := s.Dropped(); got != uint64(20-accepted) {
		t.Fatalf("dropped %d, want %d", got, 20-accepted)
	}
	if err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if sent.Load() != int32(accepted) {
		t.Fatalf("sent %d of %d accepted hints", sent.Load(), accepted)
	}
}

// Hints to one destination go out in the order offered; a stuck destination does not delay another.
func TestHintsOrderPerDestinationAndIsolation(t *testing.T) {
	var s Hints
	release := make(chan struct{})
	var mu sync.Mutex
	var got []int
	done := make(chan struct{})
	s.Offer("stuck", func(ctx context.Context) error { <-release; return nil })
	for i := range 10 {
		s.Offer("ok", func(context.Context) error {
			mu.Lock()
			got = append(got, i)
			n := len(got)
			mu.Unlock()
			if n == 10 {
				close(done)
			}
			return nil
		})
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a stuck destination held up another")
	}
	close(release)
	mu.Lock()
	defer mu.Unlock()
	for i, v := range got {
		if v != i {
			t.Fatalf("sent out of order: %v", got)
		}
	}
}

// Concurrent offers from many requests (run with -race): every accepted hint is sent exactly once.
func TestHintsConcurrentOffers(t *testing.T) {
	var s Hints
	var sent, accepted atomic.Int64
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for range 200 {
				if s.Offer([]string{"a", "b"}[w%2], func(context.Context) error { sent.Add(1); return nil }) {
					accepted.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if sent.Load() != accepted.Load() || accepted.Load()+int64(s.Dropped()) != 1600 {
		t.Fatalf("sent %d, accepted %d, dropped %d", sent.Load(), accepted.Load(), s.Dropped())
	}
}

// Wait returns after every offered hint went out.
func TestHintsWaitReturnsWhenDrained(t *testing.T) {
	var s Hints
	if err := s.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sent atomic.Int32
	for range 5 {
		s.Offer("a", func(context.Context) error { runtime.Gosched(); sent.Add(1); return nil })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Wait(ctx); err != nil || sent.Load() != 5 {
		t.Fatalf("Wait: %v after %d of 5 sent", err, sent.Load())
	}
}
