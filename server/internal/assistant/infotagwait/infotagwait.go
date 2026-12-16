// Package infotagwait keeps which assistant conversations have a turn that ended and is not tagged with its
// information categories yet (#13246, docs/assistant/health.md "Information categories"), and settles that wait when
// someone needs the answer instead of when a timer fires.
//
// While a turn waits to be tagged, the conversation's categories are not known, and the manager tells the node so on
// every send (categories_unknown). The node takes unknown as stricter than what its live process runs with: a
// process at work, a background task included, refuses the message, and an idle one is stopped and started cold.
// The turn used to be tagged only once it had stayed still for the done delay (a minute by default), so the owner's
// quick follow-up met one of the two every time; with a background Agent running it waited in the undelivered queue
// for minutes. Resolve lets the send tag the waiting turn itself, sharing one run with every other caller at the same
// time (the settle timer included), and waits a bounded time for it: the send then carries the categories the turn
// really has, and only a tagging that fails or is late leaves them unknown, which fails closed as before.
//
// The Book also keeps how far the taggings of a conversation got (Through, Cover: the transcript seq they covered, so
// the next one reads every item after it however many turns ended meanwhile), the background turns held back for one
// merged call (Defer), and the debounce of the tagging a turn's end starts (Debounce, internal/assistant/callwindow).
// A held or debounced turn waits like any other: Has reports it, and a Resolve (a send) tags it on the spot.
//
//persona:layer application
package infotagwait

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callwindow"
)

// Book is the conversations whose latest turn waits to be tagged, by session id. The zero Book is ready and reads the
// machine's clock. No method calls out while holding its lock, except into its own clock and debounce, whose locks
// are leaves.
type Book struct {
	mu      sync.Mutex
	gen     uint64
	waiting map[string]uint64        // session id -> the turn end it waits on (gen when it was marked)
	flights map[string]chan struct{} // session id -> the tagging under way, closed when it is over
	held    map[string]*hold         // session id -> its background turns held back for one merged call
	through map[string]int           // session id -> the transcript seq its taggings covered through
	starts  callwindow.Window        // the debounce of the tagging turn ends start, by session id
	stopped bool                     // Stop: no backstop is set any more
}

// hold is a conversation's background turns held back (Defer).
type hold struct {
	since    time.Time        // when the first of them was held back
	due      time.Time        // when the backstop runs
	backstop callwindow.Timer // the merged call they get at the latest; nil when none is set
}

// SetClock makes the Book read c (its debounce and its held turns' backstop); nil is the machine's clock.
func (b *Book) SetClock(c callwindow.Clock) { b.starts.SetClock(c) }

// Set marks conversation sid as waiting for its latest turn to be tagged (on), or as tagged (off, which lets go of
// what it held back too). Each mark is a new turn end: a tagging that began before it does not clear it.
func (b *Book) Set(sid string, on bool) {
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !on {
		delete(b.waiting, sid)
		b.releaseLocked(sid)
		return
	}
	b.markLocked(sid)
}

func (b *Book) markLocked(sid string) {
	if b.waiting == nil {
		b.waiting = map[string]uint64{}
	}
	b.gen++
	b.waiting[sid] = b.gen
}

func (b *Book) releaseLocked(sid string) {
	if h := b.held[sid]; h != nil && h.backstop != nil {
		h.backstop.Stop()
	}
	delete(b.held, sid)
}

// Has reports whether conversation sid waits for a turn to be tagged: one that ended and no tagging covered yet,
// whether it waits for its debounce, is held back with other background turns, or failed. Everything that reads a
// conversation as a whole goes by it.
func (b *Book) Has(sid string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.waiting[sid]
	return ok
}

// Keeps reports whether the Book keeps anything of conversation sid: a wait, held turns or how far it was tagged.
func (b *Book) Keeps(sid string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, waiting := b.waiting[sid]
	_, through := b.through[sid]
	return waiting || b.held[sid] != nil || through
}

// Through is the transcript seq conversation sid's taggings covered through, as far as this Book knows (Cover).
func (b *Book) Through(sid string) (seq int, known bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	seq, known = b.through[sid]
	return seq, known
}

// Cover records that a tagging of conversation sid covered its transcript through seq; it never goes back.
func (b *Book) Cover(sid string, seq int) {
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.through == nil {
		b.through = map[string]int{}
	}
	if old, ok := b.through[sid]; !ok || seq > old {
		b.through[sid] = seq
	}
}

// Covered records that a tagging covered every turn of conversation sid it read: no background turn is held back any
// more, and its backstop is stopped. The wait itself ends with the run (Resolve, Start).
func (b *Book) Covered(sid string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.releaseLocked(sid)
}

// Forget lets go of everything the Book keeps of conversation sid, for one that is not tagged at all (not an
// assistant conversation, or gone).
func (b *Book) Forget(sid string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.waiting, sid)
	delete(b.through, sid)
	b.releaseLocked(sid)
}

// Defer holds conversation sid's waiting turns back for one merged call: they are background turns, and the
// conversation keeps waiting (Has; a Resolve still tags them on the spot). It reports whether they are due instead:
// the first of them was held back at least after ago. Otherwise it makes sure tag runs once for them when that time
// comes; the conversation's next tagging covers them sooner (Covered). A shorter after moves that run earlier.
func (b *Book) Defer(ctx context.Context, sid string, after time.Duration, tag func(context.Context) bool) (due bool) {
	if sid == "" {
		return true
	}
	now := b.starts.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.holdLocked(sid, now)
	at := h.since.Add(after)
	if !now.Before(at) {
		return true
	}
	b.armLocked(ctx, sid, h, at, now, tag)
	return false
}

// Restore holds conversation sid's turns back as a manager before this one did (since: when the first was held), and
// marks the conversation waiting: tag runs for them in wait, unless a tagging covers them sooner.
func (b *Book) Restore(ctx context.Context, sid string, since time.Time, wait time.Duration, tag func(context.Context) bool) {
	if sid == "" {
		return
	}
	now := b.starts.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.waiting[sid]; !ok {
		b.markLocked(sid)
	}
	h := b.holdLocked(sid, since)
	b.armLocked(ctx, sid, h, now.Add(max(wait, 0)), now, tag)
}

func (b *Book) holdLocked(sid string, since time.Time) *hold {
	if b.held == nil {
		b.held = map[string]*hold{}
	}
	h := b.held[sid]
	if h == nil {
		h = &hold{since: since}
		b.held[sid] = h
	}
	return h
}

// armLocked sets h's backstop to run tag at at, unless one set already runs no later.
func (b *Book) armLocked(ctx context.Context, sid string, h *hold, at, now time.Time, tag func(context.Context) bool) {
	if h.backstop != nil && !h.due.After(at) || b.stopped {
		return
	}
	if h.backstop != nil {
		h.backstop.Stop()
	}
	ctx = context.WithoutCancel(ctx)
	h.due = at
	h.backstop = b.starts.AfterFunc(at.Sub(now), func() {
		b.mu.Lock()
		if b.held[sid] != h {
			b.mu.Unlock()
			return
		}
		h.backstop = nil
		if _, ok := b.waiting[sid]; !ok {
			b.markLocked(sid)
		}
		b.mu.Unlock()
		b.Start(ctx, sid, tag)
	})
}

// Scheduled reports whether a tagging of conversation sid is set to start on its own: at the end of its debounce
// window, or as the merged call of its held background turns.
func (b *Book) Scheduled(sid string) bool {
	if b.starts.Waiting(sid) {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.held[sid]
	return h != nil && h.backstop != nil
}

// Debounce starts settling conversation sid's wait the way Start does, at most once per window: at once when no
// tagging started from here in the last window, otherwise when the window ends, for every turn that ended inside it
// (internal/assistant/callwindow). Until then sid waits as an untagged turn does, and a Resolve (a send) still tags it
// on the spot; a window's end that finds nothing waiting starts nothing and opens no new window. A window that is not
// positive starts it at once; a conversation that waits for nothing starts nothing and leaves the window as it was.
func (b *Book) Debounce(ctx context.Context, sid string, window time.Duration, tag func(context.Context) bool) {
	b.mu.Lock()
	_, waiting := b.waiting[sid]
	b.mu.Unlock()
	if sid == "" || !waiting {
		return
	}
	ctx = context.WithoutCancel(ctx)
	b.starts.Run(sid, window, func() bool { return b.Start(ctx, sid, tag) })
}

// Stop stops the Book's timers, the debounce's and the backstops', for a process (or a test) that is ending: turns
// still waiting stay waiting, and a Resolve still tags them. What a restart must take up again is the store's
// (internal/assistant/infotag keeps it).
func (b *Book) Stop() {
	b.starts.Stop()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	for _, h := range b.held {
		if h.backstop != nil {
			h.backstop.Stop()
			h.backstop = nil
		}
	}
}

// Now is the time on the Book's clock.
func (b *Book) Now() time.Time { return b.starts.Now() }

// Resolve settles conversation sid's wait and reports whether it is over: true at once when sid waits for nothing.
// Otherwise tag runs (or the run already under way is joined): it tags the conversation's turns that wait and reports
// whether nothing is left to tag; false (a turn could not be read or tagged, or a newer turn is running) leaves sid
// waiting. When the run it joined held background turns back (Defer), tag runs for them too: the caller's tag does not
// hold them back. The caller waits at most wait, or until ctx ends, and gets false when the run is not over by then.
// The run itself is not cut by the caller giving up: it goes on under ctx's values without its cancellation, so a slow
// tagging still settles the wait for the next caller. A turn that ends while the run is under way keeps sid waiting.
func (b *Book) Resolve(ctx context.Context, sid string, wait time.Duration, tag func(context.Context) bool) bool {
	if sid == "" {
		return true
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for range 2 {
		done, waiting, joined := b.begin(ctx, sid, tag)
		if !waiting {
			return true
		}
		select {
		case <-done:
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
		b.mu.Lock()
		_, waiting = b.waiting[sid]
		held := b.held[sid] != nil
		b.mu.Unlock()
		if !waiting || !joined || !held {
			return !waiting
		}
	}
	return false
}

// Start begins settling conversation sid's wait the way Resolve does, without anyone waiting for it: when a turn ends,
// so a send that comes soon after joins a tagging already under way instead of starting it on its own path. Nothing
// happens when sid waits for nothing or a run is already under way. It reports whether sid waits.
func (b *Book) Start(ctx context.Context, sid string, tag func(context.Context) bool) bool {
	if sid == "" {
		return false
	}
	_, waiting, _ := b.begin(ctx, sid, tag)
	return waiting
}

// begin starts the run settling sid's wait, or finds the one under way (joined), and returns the channel closed when
// that run is over. waiting is false when sid waits for nothing (no run).
func (b *Book) begin(ctx context.Context, sid string, tag func(context.Context) bool) (done chan struct{}, waiting, joined bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	gen, ok := b.waiting[sid]
	if !ok {
		return nil, false, false
	}
	done, running := b.flights[sid]
	if !running {
		done = make(chan struct{})
		if b.flights == nil {
			b.flights = map[string]chan struct{}{}
		}
		b.flights[sid] = done
		go b.run(context.WithoutCancel(ctx), sid, gen, done, tag)
	}
	return done, true, running
}

// run is one tagging of sid's turn end gen: it clears the wait only when tag settled it and no turn ended since.
func (b *Book) run(ctx context.Context, sid string, gen uint64, done chan struct{}, tag func(context.Context) bool) {
	settled := false
	defer func() {
		b.mu.Lock()
		if settled && b.waiting[sid] == gen {
			delete(b.waiting, sid)
		}
		delete(b.flights, sid)
		b.mu.Unlock()
		close(done)
	}()
	settled = tag(ctx)
}
