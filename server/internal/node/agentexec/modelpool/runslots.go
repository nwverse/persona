package modelpool

import (
	"context"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// RunSlots bounds how many model.run calls run at once. The others wait, and the one that came first goes first. The
// limit may change at any time: a higher one lets waiting calls start at once, a lower one lets the running calls finish.
type RunSlots struct {
	mu      sync.Mutex
	limit   proto.ModelRunSlots
	running int
	waiting []chan struct{} // oldest first; closed when its call gets a slot
}

// NewRunSlots lets limit calls run at once.
func NewRunSlots(limit proto.ModelRunSlots) *RunSlots { return &RunSlots{limit: limit} }

// Configure takes the limit a node.configure gives, unless a later one came before it. seen is the highest Seq the
// call's connection has had, kept with the connection and read and written only here. ctx is the call's: once its
// connection has ended, the next one's limit may be in force already.
func (s *RunSlots) Configure(ctx context.Context, u proto.ModelRunSlotsUpdate, seen *int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.Slots == nil || ctx.Err() != nil || u.Seq != 0 && u.Seq < *seen {
		return
	}
	*seen = max(*seen, u.Seq)
	s.limit = u.Slots.InRange()
	s.fill()
}

// Acquire waits for a slot until ctx ends and reports whether it got one, which the caller then gives back with Release.
func (s *RunSlots) Acquire(ctx context.Context) bool {
	turn := make(chan struct{})
	s.mu.Lock()
	s.waiting = append(s.waiting, turn)
	s.fill()
	s.mu.Unlock()
	select {
	case <-turn:
		return true
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.waiting, turn); i >= 0 {
		s.waiting = slices.Delete(s.waiting, i, i+1)
	} else { // its slot came just as ctx ended
		s.running--
		s.fill()
	}
	return false
}

// Release gives back a slot Acquire got.
func (s *RunSlots) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	s.fill()
}

// fill hands the free slots to the calls waiting longest; the caller holds mu.
func (s *RunSlots) fill() {
	for s.running < int(s.limit) && len(s.waiting) > 0 {
		close(s.waiting[0])
		s.waiting = s.waiting[1:]
		s.running++
	}
}
