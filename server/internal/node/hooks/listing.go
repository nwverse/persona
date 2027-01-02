package hooks

import (
	"log"
	"sync"
	"time"
)

// ListingDrops records suppressed session updates until the manager opens the
// listing gate. A new connection starts a new rate limit and count.
type ListingDrops struct {
	mu          sync.Mutex
	since, last time.Time
	count       int
	logged      bool
}

const listingLogEvery = 30 * time.Second
const listingWarnAfter = 30 * time.Second

func (d *ListingDrops) Begin(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.since, d.last, d.count, d.logged = now, time.Time{}, 0, false
}

func (d *ListingDrops) Drop(now time.Time, source, reason string, logger *log.Logger) {
	d.mu.Lock()
	if d.since.IsZero() {
		d.since = now
	}
	d.count++
	if !d.last.IsZero() && now.Sub(d.last) < listingLogEvery {
		d.mu.Unlock()
		return
	}
	count, elapsed := d.count, now.Sub(d.since)
	d.count, d.last, d.logged = 0, now, true
	d.mu.Unlock()
	if logger == nil {
		return
	}
	if elapsed >= listingWarnAfter {
		logger.Printf("WARNING: session list publish blocked for %s (%s; source=%s, dropped=%d): hub cache may lag until node.configure or sessions.list opens the gate",
			elapsed.Round(time.Millisecond), reason, source, count)
		return
	}
	logger.Printf("session list publish deferred while gate pending (%s; source=%s, dropped=%d, closed=%s)",
		reason, source, count, elapsed.Round(time.Millisecond))
}

func (d *ListingDrops) Open(now time.Time, logger *log.Logger) {
	d.mu.Lock()
	logged, elapsed, count := d.logged, now.Sub(d.since), d.count
	d.logged, d.count = false, 0
	d.mu.Unlock()
	if logged && logger != nil {
		logger.Printf("session list gate opened after %s (suppressed=%d)", elapsed.Round(time.Millisecond), count)
	}
}
