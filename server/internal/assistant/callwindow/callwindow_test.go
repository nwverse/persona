package callwindow_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callwindow"
	"github.com/nwverse/persona/server/internal/assistant/callwindow/callwindowtest"
)

var start = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

// The first call after a quiet window runs at once; the ones inside it come down to one, the latest's, when the window
// ends; and a key's window is its own.
func TestWindowRunsAtOnceThenCoalesces(t *testing.T) {
	clk := callwindowtest.New(start)
	var w callwindow.Window
	w.SetClock(clk)
	var ran []string
	run := func(key, what string) bool {
		return w.Run(key, time.Minute, func() bool { ran = append(ran, what); return true })
	}

	if !run("a", "a1") || len(ran) != 1 {
		t.Fatalf("the first call did not run at once: %q", ran)
	}
	clk.Advance(10 * time.Second)
	if run("a", "a2") || run("a", "a3") || len(ran) != 1 || !w.Waiting("a") {
		t.Fatalf("calls inside the window ran at once: %q", ran)
	}
	if !run("b", "b1") || len(ran) != 2 {
		t.Fatalf("another key waited for a's window: %q", ran)
	}
	clk.Advance(49 * time.Second)
	if len(ran) != 2 {
		t.Fatalf("the waiting call ran before its window ended: %q", ran)
	}
	clk.Advance(time.Second)
	if len(ran) != 3 || ran[2] != "a3" || w.Waiting("a") {
		t.Fatalf("the window's end ran %q, want one call, the latest's (a3)", ran)
	}
	// The call at the window's end starts the next window.
	clk.Advance(30 * time.Second)
	if run("a", "a4") || len(ran) != 3 {
		t.Fatalf("a call 30s after the coalesced one ran at once: %q", ran)
	}
	clk.Advance(30 * time.Second)
	if len(ran) != 4 || ran[3] != "a4" {
		t.Fatalf("ran %q", ran)
	}
	clk.Advance(time.Hour)
	if !run("a", "a5") || len(ran) != 5 {
		t.Fatalf("a call after a quiet window waited: %q", ran)
	}
}

// A window that is not positive never waits and keeps nothing: the first call once a window is set runs at once, and a
// call waiting for a window that is gone runs with the next call. Stop drops what waits and what would wait, and still
// runs what runs at once.
func TestWindowZeroAndStop(t *testing.T) {
	clk := callwindowtest.New(start)
	var w callwindow.Window
	w.SetClock(clk)
	calls := 0
	for range 3 {
		if !w.Run("k", 0, func() bool { calls++; return true }) {
			t.Fatal("a zero window waited")
		}
	}
	if calls != 3 {
		t.Fatalf("%d calls, want 3", calls)
	}
	if !w.Run("k", time.Minute, func() bool { calls++; return true }) || calls != 4 {
		t.Fatalf("the first call with a window, after calls with none, waited: %d calls", calls)
	}
	w.Run("k", time.Minute, func() bool { calls++; return true })
	if calls != 4 || clk.Pending() != 1 {
		t.Fatalf("calls %d, timers %d", calls, clk.Pending())
	}
	if !w.Run("k", 0, func() bool { calls++; return true }) || calls != 5 || clk.Pending() != 0 || w.Waiting("k") {
		t.Fatalf("a call with no window left the one waiting for a window: calls %d, timers %d", calls, clk.Pending())
	}
	w.Run("k", time.Minute, func() bool { calls++; return true })
	w.Run("k", time.Minute, func() bool { calls++; return true })
	if calls != 6 || clk.Pending() != 1 {
		t.Fatalf("calls %d, timers %d", calls, clk.Pending())
	}
	w.Stop()
	if clk.Pending() != 0 || w.Waiting("k") {
		t.Fatal("Stop left a call waiting")
	}
	w.Run("k", time.Minute, func() bool { calls++; return true })
	clk.Advance(time.Hour)
	if calls != 6 {
		t.Fatalf("a call ran after Stop: %d", calls)
	}
	if !w.Run("other", time.Minute, func() bool { calls++; return true }) || calls != 7 {
		t.Fatal("after Stop a call due at once did not run")
	}
}

// A waiting call that finds nothing left to do when its window ends (the owner turned the calls off meanwhile) starts no
// new window: the next call runs at once.
func TestWindowCallThatDidNothingStartsNoWindow(t *testing.T) {
	clk := callwindowtest.New(start)
	var w callwindow.Window
	w.SetClock(clk)
	calls := 0
	call := func() bool { calls++; return true }
	w.Run("k", time.Minute, call)
	clk.Advance(5 * time.Second)
	w.Run("k", time.Minute, func() bool { return false }) // by the window's end there is nothing to do
	clk.Advance(55 * time.Second)
	clk.Advance(5 * time.Second)
	if !w.Run("k", time.Minute, call) || calls != 2 {
		t.Fatalf("a call after an empty window end waited: %d calls", calls)
	}
}

// A window made shorter while a call waits brings the call forward to the shorter window's end; a longer one leaves it
// where it was. The timer the call no longer waits for does not run it again.
func TestWindowShrinkBringsTheWaitingCallForward(t *testing.T) {
	clk := callwindowtest.New(start)
	var w callwindow.Window
	w.SetClock(clk)
	var ran []string
	run := func(window time.Duration, what string) {
		w.Run("k", window, func() bool { ran = append(ran, what); return true })
	}
	run(time.Hour, "first")
	clk.Advance(10 * time.Second)
	run(time.Hour, "waits an hour")
	clk.Advance(15 * time.Second)
	run(30*time.Second, "waits 30s") // 25s after the first call: due 5s from now
	if len(ran) != 1 || clk.Pending() != 1 {
		t.Fatalf("ran %q with %d timers before the shorter window ended", ran, clk.Pending())
	}
	run(2*time.Hour, "latest") // a longer window: still due when the 30s window ends
	clk.Advance(5 * time.Second)
	if len(ran) != 2 || ran[1] != "latest" {
		t.Fatalf("at the shorter window's end ran %q, want the latest call", ran)
	}
	clk.Advance(2 * time.Hour)
	if len(ran) != 2 || clk.Pending() != 0 {
		t.Fatalf("the hour's timer ran the call again: %q, %d timers", ran, clk.Pending())
	}
}
