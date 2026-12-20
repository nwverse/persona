package writerlease

import (
	"context"
	"testing"
)

// One reclaim check at a time, the loss handler at most once, and a handler that can be taken away.
func TestWatch(t *testing.T) {
	var w Watch
	if w.OnLost() != nil {
		t.Fatal("the zero Watch has a handler")
	}
	if !w.BeginReclaim() || w.BeginReclaim() {
		t.Fatal("a second reclaim check started while one ran")
	}
	w.EndReclaim()
	if !w.BeginReclaim() {
		t.Fatal("no reclaim check after the last one ended")
	}
	calls := 0
	w.SetOnLost(func() { calls++ })
	for range 3 {
		w.LostOnce(w.OnLost())
	}
	if calls != 1 {
		t.Fatalf("the loss handler ran %d times, want once", calls)
	}
	w.SetOnLost(nil)
	if w.OnLost() != nil {
		t.Fatal("SetOnLost(nil) kept the handler")
	}
}

type fence struct{ ctx context.Context }

func (f fence) Context() context.Context { return f.ctx }

// Without a fence a send is never held back; with one, Held is the fence's context until the fence is taken away.
func TestWatchHeld(t *testing.T) {
	var w Watch
	if w.Held().Done() != nil {
		t.Fatal("the zero Watch's Held can end")
	}
	gone, end := context.WithCancel(t.Context())
	end()
	w.SetFence(fence{gone})
	if w.Held().Err() == nil {
		t.Fatal("Held did not end with the fence's context")
	}
	w.SetFence(nil)
	if w.Held().Done() != nil {
		t.Fatal("SetFence(nil) kept the fence")
	}
}
