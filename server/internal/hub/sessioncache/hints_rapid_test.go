package sessioncache

import (
	"context"
	"runtime"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// hintsModel drives Hints through random interleavings of offers to two destinations and completions of the send
// in flight, against a reference model of the queue (hints.go):
//
//   - an offer is accepted iff its destination holds fewer than hintQueueDepth waiting hints and its bytes (waiting
//     and in flight) stay within hintQueueBytes, or it holds nothing at all;
//   - each destination sends its accepted hints one at a time, in the order offered, each exactly once, and a
//     stuck destination never delays the other;
//   - Dropped counts exactly the refused offers, and Wait returns once nothing is waiting or in flight.
//
// Every send blocks until the test releases it, so the state is settled between steps: after an offer to an idle
// destination its send has started, and after a release the next one has started or the queue is gone.
type hintsModel struct {
	h       Hints
	started chan int           // hint ids, as their sends start
	release map[int]chan error // each accepted hint's release
	dest    map[string]*hintDest
	next    int
	dropped uint64
}

type hintDest struct {
	inflight int // the hint being sent; 0 while none
	waiting  []int
	sizes    map[int]int
	bytes    int
	sent     []int // in the order their sends started
	accepted []int
}

func (hm *hintsModel) offer(t *rapid.T) {
	to := rapid.SampledFrom([]string{"a", "b"}).Draw(t, "to")
	size := rapid.IntRange(0, 70).Draw(t, "size")
	d := hm.dest[to]
	hm.next++
	id := hm.next
	want := len(d.waiting) < hintQueueDepth && (d.bytes == 0 || d.bytes+size <= hintQueueBytes)
	rel := make(chan error)
	got := hm.h.offer(to, size, func(context.Context) error {
		hm.started <- id
		return <-rel
	})
	if got != want {
		t.Fatalf("offer %d to %s (size %d, %d waiting, %d bytes) = %v, model wants %v", id, to, size, len(d.waiting), d.bytes, got, want)
	}
	if !got {
		hm.dropped++
		return
	}
	hm.release[id] = rel
	d.sizes[id], d.bytes = size, d.bytes+size
	d.accepted = append(d.accepted, id)
	if d.inflight == 0 {
		d.inflight = hm.await(t, to)
	} else {
		d.waiting = append(d.waiting, id)
	}
}

// await returns the next hint whose send starts, which must be to's.
func (hm *hintsModel) await(t *rapid.T, to string) int {
	select {
	case id := <-hm.started:
		d := hm.dest[to]
		d.sent = append(d.sent, id)
		if !slices.Contains(d.accepted, id) {
			t.Fatalf("hint %d started as %s's, but %s never accepted it", id, to, to)
		}
		return id
	case <-time.After(5 * time.Second):
		t.Fatalf("no send started for %s", to)
		return 0
	}
}

func (hm *hintsModel) finish(t *rapid.T) {
	to := rapid.SampledFrom([]string{"a", "b"}).Draw(t, "to")
	if hm.dest[to].inflight == 0 {
		t.Skip("nothing in flight")
	}
	hm.finishOf(t, to)
}

// finishOf lets to's send in flight return and checks what its queue does next.
func (hm *hintsModel) finishOf(t *rapid.T, to string) {
	d := hm.dest[to]
	id := d.inflight
	hm.release[id] <- nil
	delete(hm.release, id)
	d.bytes -= d.sizes[id]
	delete(d.sizes, id)
	d.inflight = 0
	if len(d.waiting) > 0 {
		d.waiting = d.waiting[1:]
		d.inflight = hm.await(t, to)
		return
	}
	hm.settle(t, to)
}

// settle waits until to's queue is gone: its drain saw nothing waiting and forgot it.
func (hm *hintsModel) settle(t *rapid.T, to string) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		hm.h.mu.Lock()
		_, held := hm.h.queues[to]
		hm.h.mu.Unlock()
		if !held {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s's queue outlived its last send", to)
		}
		runtime.Gosched()
	}
}

func (hm *hintsModel) check(t *rapid.T) {
	if got := hm.h.Dropped(); got != hm.dropped {
		t.Fatalf("Dropped = %d, model %d", got, hm.dropped)
	}
	busy := false
	for to, d := range hm.dest {
		if !slices.Equal(d.sent, d.accepted[:len(d.sent)]) {
			t.Fatalf("%s sent %v, not in the order offered %v", to, d.sent, d.accepted)
		}
		busy = busy || d.inflight != 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if err := hm.h.Wait(ctx); (err == nil) == busy {
		t.Fatalf("Wait = %v with a send in flight = %v", err, busy)
	}
}

func TestRapidHintsFollowItsModel(t *testing.T) {
	oldDepth, oldBytes, oldWait := hintQueueDepth, hintQueueBytes, hintSendWait
	hintQueueDepth, hintQueueBytes, hintSendWait = 3, 100, time.Hour
	t.Cleanup(func() { hintQueueDepth, hintQueueBytes, hintSendWait = oldDepth, oldBytes, oldWait })
	rapid.Check(t, func(t *rapid.T) {
		hm := &hintsModel{started: make(chan int, 1), release: map[int]chan error{},
			dest: map[string]*hintDest{"a": {sizes: map[int]int{}}, "b": {sizes: map[int]int{}}}}
		defer func() { // let every blocked send go, so no goroutine outlives the run
			for _, to := range []string{"a", "b"} {
				for d := hm.dest[to]; d.inflight != 0; {
					hm.release[d.inflight] <- nil
					d.inflight = 0
					if len(d.waiting) > 0 {
						d.inflight, d.waiting = <-hm.started, d.waiting[1:]
					}
				}
			}
		}()
		t.Repeat(map[string]func(*rapid.T){
			"offer":  hm.offer,
			"finish": hm.finish,
			"":       hm.check,
		})
		for _, to := range []string{"a", "b"} { // drain: every accepted hint went out exactly once, in order
			for hm.dest[to].inflight != 0 {
				hm.finishOf(t, to)
			}
			d := hm.dest[to]
			if !slices.Equal(d.sent, d.accepted) {
				t.Fatalf("%s sent %v, accepted %v", to, d.sent, d.accepted)
			}
		}
	})
}

// The byte budget from the review on #53332: hints carrying an opened item's images must not pile up behind a stalled
// bus. A hint larger than the budget still goes out into an empty queue.
func TestHintsBoundTheirBytes(t *testing.T) {
	oldBytes := hintQueueBytes
	hintQueueBytes = 100
	t.Cleanup(func() { hintQueueBytes = oldBytes })
	var h Hints
	stuck := make(chan struct{})
	defer close(stuck)
	send := func(context.Context) error { <-stuck; return nil }
	if !h.offer("a", 500, send) {
		t.Fatal("an oversized hint was refused by an empty queue")
	}
	if h.offer("a", 1, send) {
		t.Fatal("a hint was queued behind one already over the budget")
	}
	if !h.offer("b", 60, send) || !h.offer("b", 40, send) || h.offer("b", 1, send) {
		t.Fatal("the budget is not exactly hintQueueBytes")
	}
	if h.Dropped() != 2 {
		t.Fatalf("Dropped = %d, want 2", h.Dropped())
	}
}
