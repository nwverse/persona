package sessioncache

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// hintQueueDepth is the queue depth per destination, hintQueueBytes the encoded bytes its hints may hold (the one
// being sent included), and hintSendWait the longest one send may wait for the bus. A hint carrying an opened item
// can carry its images, so the count alone would let a stalled bus hold 64 of them. Vars so tests change them.
var (
	hintQueueDepth = 64
	hintQueueBytes = 4 << 20
	hintSendWait   = 5 * time.Second
)

// Hints sends the hub's best-effort events to a manager off the request that produced them. An app's items read told
// the assistant manager about the cards on the page it read (session.inline_view_page) by a bus notify made inside
// the HTTP handler with no deadline. A notify waits for room in its lane's write queue and then for the physical
// write, so while the bus to the manager was backed up the read, whose node call took 2ms, answered after 11-15s, or
// not at all within the client's timeout. The manager treats these events as hints and drops them itself when its
// own queue is full, so the hub can drop them as well: each destination has a short queue drained in order by one
// goroutine, each send is bounded by a deadline, and a hint offered to a full queue is dropped. A queue is full at
// hintQueueDepth hints or hintQueueBytes bytes; a single hint larger than that goes out only into an empty queue, so a
// destination holds at most the budget or one hint. Its zero value is ready to use.
type Hints struct {
	mu      sync.Mutex
	queues  map[string]*hintQueue
	dropped uint64
	idle    chan struct{} // closed when the last queue empties; nil while none is waited for
}

type hintQueue struct {
	pending []queuedHint
	bytes   int // the encoded size of the pending hints and of the one being sent
	running bool
}

type queuedHint struct {
	send func(context.Context) error
	size int
}

// Hints is the cache's hint sender (Hints). Its zero value is ready to use.
func (c *Cache) Hints() *Hints { return &c.hints }

// Send is Offer for one event to manager to: params are encoded now, so the caller may change them afterwards, and
// notify sends them with the queue's bounded wait. A dropped hint is logged once per hundred, not once per read,
// while the bus stays backed up.
func (s *Hints) Send(to, event string, params any, notify func(ctx context.Context, to, event string, params any) error,
	logf func(format string, args ...any)) {
	raw, err := json.Marshal(params)
	if err != nil {
		return
	}
	if s.offer(to, len(raw), func(ctx context.Context) error { return notify(ctx, to, event, json.RawMessage(raw)) }) {
		return
	}
	if n := s.Dropped(); n%100 == 1 && logf != nil {
		logf("assistant: %s to %s dropped: its bus is backed up (%d hints dropped so far)", event, to, n)
	}
}

// Offer queues send for destination to and returns at once. send gets a context bounded by hintSendWait. It reports
// false when the destination's queue is full and the hint was dropped.
func (s *Hints) Offer(to string, send func(context.Context) error) bool { return s.offer(to, 0, send) }

// offer is Offer for a hint holding size encoded bytes until it is sent.
func (s *Hints) offer(to string, size int, send func(context.Context) error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queues == nil {
		s.queues = map[string]*hintQueue{}
	}
	q := s.queues[to]
	if q == nil {
		q = &hintQueue{}
		s.queues[to] = q
	}
	if len(q.pending) >= hintQueueDepth || q.bytes > 0 && q.bytes+size > hintQueueBytes {
		s.dropped++
		return false
	}
	q.pending = append(q.pending, queuedHint{send: send, size: size})
	q.bytes += size
	if !q.running {
		q.running = true
		go s.drain(to, q, hintSendWait)
	}
	return true
}

// Dropped is how many hints were dropped on a full queue (by count or by bytes) so far.
func (s *Hints) Dropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// Wait returns once every hint offered so far has been sent (or given up on), or when ctx ends.
func (s *Hints) Wait(ctx context.Context) error {
	s.mu.Lock()
	if len(s.queues) == 0 {
		s.mu.Unlock()
		return nil
	}
	if s.idle == nil {
		s.idle = make(chan struct{})
	}
	idle := s.idle
	s.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// drain sends q's hints in order until it is empty, then forgets it.
func (s *Hints) drain(to string, q *hintQueue, wait time.Duration) {
	for {
		s.mu.Lock()
		if len(q.pending) == 0 {
			q.running = false
			if s.queues[to] == q {
				delete(s.queues, to)
			}
			if len(s.queues) == 0 && s.idle != nil {
				close(s.idle)
				s.idle = nil
			}
			s.mu.Unlock()
			return
		}
		next := q.pending[0]
		q.pending[0] = queuedHint{}
		q.pending = q.pending[1:]
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		_ = next.send(ctx)
		cancel()
		s.mu.Lock()
		q.bytes -= next.size
		s.mu.Unlock()
	}
}
