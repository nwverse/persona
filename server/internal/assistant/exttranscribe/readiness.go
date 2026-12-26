package exttranscribe

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	// readinessFresh is how old an answer may be before a look asks again, and the shortest wait between two asks that
	// nothing prompted.
	readinessFresh = 30 * time.Second
	// readinessIdle is how long a ready answer stands while nobody looks.
	readinessIdle = 10 * time.Minute
	// readinessRetry is how soon the loop looks again when an ask of somebody else's was in flight.
	readinessRetry = time.Second
)

// Choice is the contribution an answer is for.
type Choice struct {
	Key    string // tells it from another choice: the contribution, with the installation it is pinned to
	Ref    string // the contribution, as Transcribers takes it
	Chosen bool   // it may transcribe: it is still the installation the owner named
}

// Asker is what a Readiness takes from the assistant to ask. Each func is called at each ask.
type Asker struct {
	Transcribers func() Transcribers
	// Choice is the owner's choice now; false while the settings cannot be read.
	Choice func(ctx context.Context) (Choice, bool)
	// Timeout is how long the contribution may take to answer.
	Timeout time.Duration
	// Announce tells the open pages to read the assistant again: another answer was published than the last one.
	Announce func()
}

// Readiness caches whether the contribution the owner chose can transcribe live. That is all it says: whether a meeting
// may use it now also takes a running recording extension, which the assistant adds. The zero value is ready to use.
//
// The question is the contribution's info. The bundled extensions answer it from their own settings, without a call to
// the paid service behind them. It is asked:
//   - when the extensions or the choice change;
//   - when somebody looks and the answer is older than readinessFresh;
//   - else every readinessIdle, or sooner after an answer that it cannot: after readinessFresh, then after as long as it
//     has been unable, up to readinessIdle, so that a service that comes back is noticed on a page left open.
//
// An answer is for one choice: another one, or other transcribers, drops it before an ask in flight can publish an old
// result. A change of the registry only has it asked again, and the answer stands meanwhile, so an unrelated change never
// makes a ready hub look unavailable. A slow ask does not hold up readers of the cache.
type Readiness struct {
	ready     atomic.Bool
	probe     sync.Mutex // held by the one ask in flight
	mu        sync.Mutex
	at        time.Time // when the answer was published (zero: none stands)
	unable    time.Time // when the first of the present answers that it cannot was published (zero: it can)
	stale     bool      // asked again at the next look or turn of the loop; the answer stands meanwhile
	told      bool      // the answer last announced
	choice    string    // the choice the answer is for (or will be, once at is set)
	gen       uint64    // counts the answers dropped
	changes   uint64    // counts the changes of the registry
	wake      chan struct{}
	published chan struct{} // closed when an answer is published
}

// Changed: the extensions' registry changed. The answer is asked again and stands meanwhile.
func (c *Readiness) Changed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.changes++
	c.stale, c.unable = true, time.Time{}
	c.wakeLocked()
}

// Reset: the transcribers changed. No answer stands until one is asked.
func (c *Readiness) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(c.choice)
}

// Choose: the owner's choice is key now. Another one than the answer's drops the answer.
func (c *Readiness) Choose(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if key != c.choice {
		c.dropLocked(key)
	}
}

// dropLocked drops the answer: none stands for choice until an ask publishes one (an older ask never does).
func (c *Readiness) dropLocked(choice string) {
	c.gen++
	c.at, c.unable, c.stale, c.choice = time.Time{}, time.Time{}, false, choice
	c.ready.Store(false)
	c.wakeLocked()
}

// wakeLocked has the loop look at once.
func (c *Readiness) wakeLocked() {
	select {
	case c.wakeChanLocked() <- struct{}{}:
	default:
	}
}

func (c *Readiness) wakeChanLocked() chan struct{} {
	if c.wake == nil {
		c.wake = make(chan struct{}, 1)
	}
	return c.wake
}

// Cached is the answer as it stands. Nothing is asked.
func (c *Readiness) Cached() bool { return c.ready.Load() }

// Look is the answer as it stands, for a page: it never waits. An answer that is not fresh is asked again behind it, and
// the pages are told when it comes out otherwise.
func (c *Readiness) Look(ctx context.Context, by Asker) bool {
	c.mu.Lock()
	due := c.stale || c.at.IsZero() || time.Since(c.at) >= readinessFresh
	c.mu.Unlock()
	if due && by.Transcribers() != nil {
		go c.Refresh(ctx, by)
	}
	return c.ready.Load()
}

// Refresh is the answer, asked first when it is not fresh and no ask is in flight.
func (c *Readiness) Refresh(ctx context.Context, by Asker) bool {
	c.ask(ctx, by, readinessFresh)
	return c.ready.Load()
}

// Await is Refresh for something decided now: while no answer stands (none yet, or the choice just changed) it waits for
// the ask in flight, or its own, until ctx ends.
func (c *Readiness) Await(ctx context.Context, by Asker) bool {
	for {
		c.ask(ctx, by, readinessFresh)
		c.mu.Lock()
		stands := !c.at.IsZero()
		if c.published == nil {
			c.published = make(chan struct{})
		}
		published := c.published
		c.mu.Unlock()
		if stands || ctx.Err() != nil {
			return c.ready.Load()
		}
		select {
		case <-published:
		case <-ctx.Done():
		}
	}
}

// Loop asks when something changed and when the answer has stood long enough (Readiness), until ctx ends.
func (c *Readiness) Loop(ctx context.Context, by Asker) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		c.ask(ctx, by, 0)
		c.mu.Lock()
		wait, wake := readinessRetry, c.wakeChanLocked()
		if !c.at.IsZero() && !c.stale {
			wait = max(wait, time.Until(c.at.Add(c.standsLocked())))
		}
		c.mu.Unlock()
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
		}
	}
}

// standsLocked is how long the answer stands while nobody looks and nothing changes.
func (c *Readiness) standsLocked() time.Duration {
	if c.unable.IsZero() {
		return readinessIdle
	}
	return min(max(c.at.Sub(c.unable), readinessFresh), readinessIdle)
}

// ask publishes an answer unless the one that stands is younger than fresh (0: than standsLocked says) or another ask is
// in flight.
func (c *Readiness) ask(ctx context.Context, by Asker, fresh time.Duration) {
	if !c.probe.TryLock() {
		return
	}
	defer c.probe.Unlock()
	for ctx.Err() == nil {
		c.mu.Lock()
		most := fresh
		if most == 0 {
			most = c.standsLocked()
		}
		at, stale, gen, changes := c.at, c.stale, c.gen, c.changes
		c.mu.Unlock()
		if !at.IsZero() && !stale && time.Since(at) < most {
			return
		}
		ready, choice := by.ask(ctx)
		if ctx.Err() != nil {
			return // the ask was given up, not answered
		}
		c.mu.Lock()
		if c.gen != gen {
			c.mu.Unlock()
			continue // the choice changed during the ask: never publish its old answer
		}
		c.at, c.choice = time.Now(), choice
		c.stale = c.changes != changes // what changed during the ask may not be in its answer: ask again
		if ready {
			c.unable = time.Time{}
		} else if c.unable.IsZero() {
			c.unable = c.at
		}
		c.ready.Store(ready)
		announce := c.told != ready
		c.told = ready
		if announce {
			c.wakeLocked() // how long the loop waits depends on the answer, and a look may have asked
		}
		if c.published != nil {
			close(c.published)
			c.published = nil
		}
		c.mu.Unlock()
		if announce && by.Announce != nil {
			by.Announce()
		}
	}
}

// ask asks the owner's choice whether it can transcribe live (docs/assistant/meeting-minutes.md "Which one transcribes":
// protocol 1 with live and no setup), and says which choice that was.
func (by Asker) ask(ctx context.Context) (ready bool, choice string) {
	trans := by.Transcribers()
	if trans == nil {
		return false, ""
	}
	ctx, cancel := context.WithTimeout(ctx, by.Timeout)
	defer cancel()
	now, ok := by.Choice(ctx)
	if !ok || !now.Chosen {
		return false, now.Key
	}
	info, err := trans.TranscriptionInfo(ctx, now.Ref)
	return err == nil && info.Protocol == extwire.TranscriptionProtocol && info.Setup == "" &&
		slices.Contains(info.Features, extwire.TranscriptionLive), now.Key
}
