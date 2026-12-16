package infotagwait

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callwindow/callwindowtest"
)

// A conversation with no turn waiting is settled at once, without tagging; Set marks and clears one.
func TestResolveWithNothingWaiting(t *testing.T) {
	var b Book
	calls := 0
	tag := func(context.Context) bool { calls++; return true }
	if !b.Resolve(context.Background(), "qa-1", time.Second, tag) || calls != 0 {
		t.Fatalf("nothing waiting: want settled without a tag call, got %d calls", calls)
	}
	if !b.Resolve(context.Background(), "", time.Second, tag) || calls != 0 {
		t.Fatalf("no conversation id: want settled without a tag call, got %d calls", calls)
	}
	b.Set("", true)
	if b.Has("") {
		t.Fatal("an empty id must never wait")
	}
	b.Set("qa-1", true)
	if !b.Has("qa-1") {
		t.Fatal("a marked turn must wait")
	}
	b.Set("qa-1", false)
	if b.Has("qa-1") {
		t.Fatal("a cleared turn must not wait")
	}
}

// The owner's message right after a turn ended tags that turn on the spot: a tagging that settles it clears the wait,
// and one that fails (or finds a newer turn at work) leaves the conversation waiting, so the send stays fail-closed.
func TestResolveTagsTheWaitingTurnOnDemand(t *testing.T) {
	var b Book
	b.Set("qa-1", true)
	if b.Resolve(context.Background(), "qa-1", time.Second, func(context.Context) bool { return false }) {
		t.Fatal("a failed tagging must not settle the wait")
	}
	if !b.Has("qa-1") {
		t.Fatal("a failed tagging must leave the conversation waiting")
	}
	if !b.Resolve(context.Background(), "qa-1", time.Second, func(context.Context) bool { return true }) {
		t.Fatal("a tagging that settles must report settled")
	}
	if b.Has("qa-1") {
		t.Fatal("a settled tagging must clear the wait")
	}
	if b.Has("qa-2") {
		t.Fatal("another conversation must be untouched")
	}
}

// Callers at the same time (several sends, the settle timer) share one tagging run.
func TestResolveSharesOneRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book
		b.Set("qa-1", true)
		release := make(chan struct{})
		var calls atomic.Int32
		tag := func(context.Context) bool {
			calls.Add(1)
			<-release
			return true
		}
		const callers = 5
		var wg sync.WaitGroup
		results := make(chan bool, callers)
		for range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results <- b.Resolve(context.Background(), "qa-1", 5*time.Second, tag)
			}()
		}
		// Every caller joins before the run is let go: each one waits on the run, which waits on release.
		synctest.Wait()
		if n := calls.Load(); n != 1 {
			t.Fatalf("tag started %d times before the run was let go, want once", n)
		}
		close(release)
		wg.Wait()
		close(results)
		for ok := range results {
			if !ok {
				t.Fatal("every joined caller must see the shared run settle the wait")
			}
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("tag ran %d times, want once", n)
		}
	})
}

// A turn that ends while its predecessor is being tagged is a new wait: the older run does not clear it.
func TestResolveKeepsATurnThatEndedDuringTheRun(t *testing.T) {
	var b Book
	b.Set("qa-1", true)
	ok := b.Resolve(context.Background(), "qa-1", time.Second, func(context.Context) bool {
		b.Set("qa-1", true) // the next turn ended while this one was tagged
		return true
	})
	if ok || !b.Has("qa-1") {
		t.Fatalf("a newer turn end must keep the conversation waiting (settled %v)", ok)
	}
	if !b.Resolve(context.Background(), "qa-1", time.Second, func(context.Context) bool { return true }) || b.Has("qa-1") {
		t.Fatal("the newer turn must settle on its own run")
	}
}

// A caller waits a bounded time: past it the send goes on unknown (fail-closed), while the run goes on and settles
// the wait for the next caller. A caller whose context ends gives up too, without cutting the run.
func TestResolveIsBoundedAndTheRunOutlivesTheCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book
		b.Set("qa-1", true)
		release := make(chan struct{})
		finished := make(chan struct{})
		var runCtxErr error
		tag := func(ctx context.Context) bool {
			<-release
			runCtxErr = ctx.Err()
			close(finished)
			return true
		}
		start := time.Now()
		if b.Resolve(context.Background(), "qa-1", 30*time.Millisecond, tag) {
			t.Fatal("a run not over within the wait must not report settled")
		}
		if waited := time.Since(start); waited != 30*time.Millisecond {
			t.Fatalf("the caller waited %v, want the bound", waited)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if b.Resolve(ctx, "qa-1", time.Second, tag) {
			t.Fatal("a caller whose context ended must not report settled")
		}
		close(release)
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("the run never finished")
		}
		if runCtxErr != nil {
			t.Fatalf("the run must not be cut by its caller: %v", runCtxErr)
		}
		// The run clears the wait once its tagging returns.
		synctest.Wait()
		if b.Has("qa-1") {
			t.Fatal("the run that outlived its caller must still settle the wait")
		}
		if !b.Resolve(context.Background(), "qa-1", time.Second, func(context.Context) bool { t.Fatal("no tag once settled"); return false }) {
			t.Fatal("the next caller must find the wait settled")
		}
	})
}

// A tagging that panics still ends its run: the wait stays, and a later caller runs a new tagging.
func TestResolveRunEndsOnPanic(t *testing.T) {
	var b Book
	b.Set("qa-1", true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		b.run(context.Background(), "qa-1", b.waiting["qa-1"], make(chan struct{}), func(context.Context) bool { panic("qa: boom") })
	}()
	<-done
	if !b.Has("qa-1") {
		t.Fatal("a panicking tagging must not clear the wait")
	}
	if !b.Resolve(context.Background(), "qa-1", time.Second, func(context.Context) bool { return true }) {
		t.Fatal("a later caller must run a new tagging")
	}
}

// A turn's end starts the tagging with no one waiting for it (Start); a send that comes while it runs joins that run
// rather than starting another, and one after it finds the wait settled. Start does nothing for a conversation that waits
// for nothing, and a failed run leaves the conversation waiting.
func TestStartBeginsTheRunASendJoins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book
		var calls atomic.Int32
		tag := func(context.Context) bool { calls.Add(1); return true }
		if b.Start(context.Background(), "qa-1", tag) || b.Start(context.Background(), "", tag) {
			t.Fatal("Start must report nothing waiting for a conversation with no turn to tag")
		}
		synctest.Wait()
		if n := calls.Load(); n != 0 {
			t.Fatalf("Start tagged a conversation waiting for nothing: %d calls", n)
		}

		b.Set("qa-1", true)
		release := make(chan struct{})
		slow := func(context.Context) bool { calls.Add(1); <-release; return true }
		if !b.Start(context.Background(), "qa-1", slow) {
			t.Fatal("Start must report a waiting conversation")
		}
		synctest.Wait()
		joined := make(chan bool, 1)
		go func() { joined <- b.Resolve(context.Background(), "qa-1", 5*time.Second, tag) }()
		synctest.Wait()
		close(release)
		if !<-joined {
			t.Fatal("a send that joined the started run must see it settle the wait")
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("tag ran %d times, want the started run only", n)
		}
		if !b.Resolve(context.Background(), "qa-1", time.Second, tag) || calls.Load() != 1 {
			t.Fatal("a send after the started run settled must not tag again")
		}

		b.Set("qa-1", true)
		b.Start(context.Background(), "qa-1", func(context.Context) bool { return false })
		synctest.Wait()
		if !b.Has("qa-1") {
			t.Fatal("a failed started run must leave the conversation waiting")
		}
	})
}

var clockStart = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

// Cover keeps the seq a conversation's taggings covered through, never going back; Forget lets go of everything kept
// of a conversation that is not tagged at all, and Set off of what it held back.
func TestThroughAndForget(t *testing.T) {
	var b Book
	if _, known := b.Through("qa-1"); known || b.Keeps("qa-1") {
		t.Fatal("a conversation never tagged has a seq")
	}
	b.Cover("qa-1", 12)
	b.Cover("qa-1", 7)
	if seq, known := b.Through("qa-1"); !known || seq != 12 {
		t.Fatalf("Through = %d %v, want 12", seq, known)
	}
	b.Set("qa-1", true)
	b.Defer(context.Background(), "qa-1", time.Minute, func(context.Context) bool { return true })
	b.Forget("qa-1")
	if b.Keeps("qa-1") || b.Has("qa-1") {
		t.Fatal("Forget kept something")
	}
	b.Set("qa-2", true)
	b.Defer(context.Background(), "qa-2", time.Minute, func(context.Context) bool { return true })
	b.Set("qa-2", false)
	if b.Keeps("qa-2") {
		t.Fatal("Set off kept the held turns")
	}
	b.Stop()
}

// Background turns held back (Defer) keep the conversation waiting for every use, a send included: a Resolve that
// joins the run that held them back tags them itself. At the latest after the background window one run tags them;
// a tagging that covers them first stops it, and a shorter window moves it earlier.
func TestHeldTurnsWaitForEveryUseUntilCovered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clk := callwindowtest.New(clockStart)
		var b Book
		b.SetClock(clk)
		var held, tagged atomic.Int32
		var window atomic.Int64
		window.Store(int64(10 * time.Minute))
		var hold func(context.Context) bool
		hold = func(ctx context.Context) bool { // a turn end's tagging: holds background turns back until due
			if !b.Defer(ctx, "qa-1", time.Duration(window.Load()), hold) {
				held.Add(1)
				return false
			}
			tagged.Add(1)
			b.Covered("qa-1")
			return true
		}
		send := func(context.Context) bool { tagged.Add(1); b.Covered("qa-1"); return true } // a send never holds back

		b.Set("qa-1", true)
		b.Start(context.Background(), "qa-1", hold)
		synctest.Wait()
		if !b.Has("qa-1") || !b.Scheduled("qa-1") || held.Load() != 1 || tagged.Load() != 0 {
			t.Fatalf("held: waiting %v, scheduled %v, held %d, tagged %d", b.Has("qa-1"), b.Scheduled("qa-1"), held.Load(), tagged.Load())
		}
		if !b.Resolve(context.Background(), "qa-1", time.Second, send) || b.Has("qa-1") || b.Scheduled("qa-1") || tagged.Load() != 1 {
			t.Fatalf("a send must tag held turns: waiting %v, scheduled %v, tagged %d", b.Has("qa-1"), b.Scheduled("qa-1"), tagged.Load())
		}

		// A send that joins the run holding the turns back runs its own tagging after it.
		b.Set("qa-1", true)
		gate := make(chan struct{})
		b.Start(context.Background(), "qa-1", func(ctx context.Context) bool { <-gate; return hold(ctx) })
		resolved := make(chan bool)
		go func() { resolved <- b.Resolve(context.Background(), "qa-1", time.Minute, send) }()
		synctest.Wait()
		close(gate)
		if !<-resolved || b.Has("qa-1") || tagged.Load() != 2 {
			t.Fatalf("a send joining a holding run: waiting %v, tagged %d", b.Has("qa-1"), tagged.Load())
		}

		// Left alone, the backstop tags them once the window is over; a shorter window moves it earlier.
		b.Set("qa-1", true)
		b.Start(context.Background(), "qa-1", hold)
		synctest.Wait()
		clk.Advance(2 * time.Minute)
		window.Store(int64(5 * time.Minute)) // the owner shortened it
		b.Defer(context.Background(), "qa-1", 5*time.Minute, hold)
		clk.Advance(3 * time.Minute)
		synctest.Wait()
		if b.Has("qa-1") || tagged.Load() != 3 || clk.Pending() != 0 {
			t.Fatalf("backstop: waiting %v, tagged %d, timers %d", b.Has("qa-1"), tagged.Load(), clk.Pending())
		}

		// A manager that restarts holds them back again, from when they were first held.
		b.Restore(context.Background(), "qa-2", clk.Now().Add(-time.Hour), time.Minute, func(context.Context) bool { tagged.Add(1); return true })
		if !b.Has("qa-2") || !b.Scheduled("qa-2") {
			t.Fatal("restored turns must wait with their backstop set")
		}
		clk.Advance(time.Minute)
		synctest.Wait()
		if b.Has("qa-2") || tagged.Load() != 4 {
			t.Fatalf("restored: waiting %v, tagged %d", b.Has("qa-2"), tagged.Load())
		}
	})
}

// Debounce tags the first turn after a quiet window at once, and every turn that ends inside the window in one run
// when it ends; until then the conversation waits (Has), and a Resolve (a send) tags it on the spot instead.
func TestDebounceTagsOncePerWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clk := callwindowtest.New(clockStart)
		var b Book
		b.SetClock(clk)
		var calls atomic.Int32
		var read []int
		ends := 0
		tag := func(context.Context) bool {
			calls.Add(1)
			read = append(read, ends)
			ends = 0
			return true
		}
		end := func() { ends++; b.Set("qa-1", true); b.Debounce(context.Background(), "qa-1", 30*time.Second, tag) }

		b.Debounce(context.Background(), "qa-1", 30*time.Second, tag) // nothing waits: nothing starts, no window
		end()
		synctest.Wait()
		if calls.Load() != 1 || b.Has("qa-1") {
			t.Fatalf("the first turn: %d calls, waiting %v", calls.Load(), b.Has("qa-1"))
		}
		clk.Advance(5 * time.Second)
		end()
		clk.Advance(5 * time.Second)
		end()
		synctest.Wait()
		if calls.Load() != 1 || !b.Has("qa-1") {
			t.Fatalf("turns inside the window: %d calls, waiting %v; want no call and waiting", calls.Load(), b.Has("qa-1"))
		}
		clk.Advance(20 * time.Second)
		synctest.Wait()
		if calls.Load() != 2 || b.Has("qa-1") || read[1] != 2 {
			t.Fatalf("the window's end: %d calls, waiting %v, read %v; want one call over both turns", calls.Load(), b.Has("qa-1"), read)
		}

		clk.Advance(10 * time.Second)
		end() // inside the next window
		if !b.Resolve(context.Background(), "qa-1", time.Second, tag) || calls.Load() != 3 {
			t.Fatalf("a send inside the window must tag at once: %d calls", calls.Load())
		}
		clk.Advance(time.Minute)
		synctest.Wait()
		if calls.Load() != 3 {
			t.Fatalf("the window's end tagged a settled conversation again: %d calls", calls.Load())
		}

		end() // a quiet window later: at once
		synctest.Wait()
		end() // inside its window: waits, until Stop drops it
		b.Stop()
		clk.Advance(time.Hour)
		synctest.Wait()
		if calls.Load() != 4 || clk.Pending() != 0 || !b.Has("qa-1") {
			t.Fatalf("after Stop: %d calls, %d timers, waiting %v; want 4, none, still waiting", calls.Load(), clk.Pending(), b.Has("qa-1"))
		}
	})
}
