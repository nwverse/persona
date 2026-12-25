package app

import (
	"context"
	"slices"
	"sync"
)

type saveWaiter struct {
	wantGen uint64
	done    bool
	err     error
}

// SaveTicket identifies one enqueued per-device save handed back to the caller
// for flushing outside the subsystem's state mutex.
type SaveTicket struct {
	device string
	devMu  *sync.Mutex
	waiter *saveWaiter
}

// DeviceSaves serializes coalesced durable writes per device across snapshot
// pauses and revocations:
//   - Concurrent mutations for the same device coalesce onto the latest snapshot
//     and serialize through a per-device mutex so a resumed older save can never
//     overwrite a newer mutation.
//   - Every waiter receives the error from the save attempt that persisted its
//     own generation (never masked by a later generation's nil result).
//   - Invalidate removes the device's pending snapshot, advances its generation
//     so an in-flight or resumed save skips writing stale state, and returns the
//     per-device mutex so revocation can drain any active save call.
//
// Lock order is strictly caller.mu -> mu (leaf) and devMu -> quiesce.mu -> mu.
// All fields are unexported.
type DeviceSaves[T any] struct {
	mu      sync.Mutex
	latest  map[string]T
	dirty   map[string]bool
	gen     map[string]uint64
	devMu   map[string]*sync.Mutex
	waiters map[string][]*saveWaiter
}

func (s *DeviceSaves[T]) devLockLocked(device string) *sync.Mutex {
	if s.devMu == nil {
		s.devMu = map[string]*sync.Mutex{}
	}
	m := s.devMu[device]
	if m == nil {
		m = &sync.Mutex{}
		s.devMu[device] = m
	}
	return m
}

// DeviceLock returns device's serialization mutex (creating it if absent).
func (s *DeviceSaves[T]) DeviceLock(device string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.devLockLocked(device)
}

// Generation reports device's current save generation.
func (s *DeviceSaves[T]) Generation(device string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen[device]
}

// WaiterCount reports how many callers are currently waiting on device saves.
func (s *DeviceSaves[T]) WaiterCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.waiters)
}

// Enqueue records value as device's latest state, advances its generation,
// marks it dirty for persistence, and returns a SaveTicket for Flush.
// Callers may invoke Enqueue while holding their own state mutex to preserve
// strict update order between in-memory state and persistence snapshots.
func (s *DeviceSaves[T]) Enqueue(device string, value T) SaveTicket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latest == nil {
		s.latest = map[string]T{}
	}
	if s.dirty == nil {
		s.dirty = map[string]bool{}
	}
	if s.gen == nil {
		s.gen = map[string]uint64{}
	}
	if s.waiters == nil {
		s.waiters = map[string][]*saveWaiter{}
	}
	s.latest[device] = value
	s.dirty[device] = true
	s.gen[device]++
	w := &saveWaiter{wantGen: s.gen[device]}
	s.waiters[device] = append(s.waiters[device], w)
	return SaveTicket{device: device, devMu: s.devLockLocked(device), waiter: w}
}

// Invalidate drops any queued snapshot for device, advances its generation so
// any in-flight or resumed Flush skips persisting stale state, and returns
// device's serialization mutex (if created) so callers can drain an active
// persist call outside their own lock.
func (s *DeviceSaves[T]) Invalidate(device string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.latest, device)
	delete(s.dirty, device)
	if s.gen == nil {
		s.gen = map[string]uint64{}
	}
	s.gen[device]++
	return s.devMu[device]
}

// Pending returns SaveTickets (with no waiter) for every device currently
// holding a deferred dirty snapshot ready to flush on resume.
func (s *DeviceSaves[T]) Pending() []SaveTicket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.dirty) == 0 {
		return nil
	}
	out := make([]SaveTicket, 0, len(s.dirty))
	for device := range s.dirty {
		out = append(out, SaveTicket{device: device, devMu: s.devLockLocked(device)})
	}
	return out
}

func (s *DeviceSaves[T]) removeWaiter(device string, w *saveWaiter) {
	s.mu.Lock()
	list := s.waiters[device]
	if i := slices.Index(list, w); i >= 0 {
		list = slices.Delete(list, i, i+1)
		if len(list) == 0 {
			delete(s.waiters, device)
		} else {
			s.waiters[device] = list
		}
	}
	s.mu.Unlock()
}

func waiterResult(w *saveWaiter) error {
	if w != nil && w.done {
		return w.err
	}
	return nil
}

// Flush drains all pending generations for ticket.device under its per-device
// mutex, respecting gate pause/resume and skipping stale or revoked snapshots.
// isRevoked is optional and runs outside s.mu.
func (s *DeviceSaves[T]) Flush(
	ctx context.Context,
	gate WriteGate,
	ticket SaveTicket,
	isRevoked func(device string) bool,
	persist func(ctx context.Context, value T) error,
) error {
	if ticket.waiter != nil {
		defer s.removeWaiter(ticket.device, ticket.waiter)
	}
	if persist == nil || ticket.devMu == nil {
		return nil
	}
	ticket.devMu.Lock()
	defer ticket.devMu.Unlock()

	first := true
	for {
		s.mu.Lock()
		if !s.dirty[ticket.device] {
			err := waiterResult(ticket.waiter)
			s.mu.Unlock()
			return err
		}
		v, ok := s.latest[ticket.device]
		gen := s.gen[ticket.device]
		delete(s.dirty, ticket.device)
		s.mu.Unlock()
		if !ok {
			s.mu.Lock()
			err := waiterResult(ticket.waiter)
			s.mu.Unlock()
			return err
		}
		release, admitted := gate.AcquireOrDefer(ctx, func() {
			s.mu.Lock()
			if s.gen[ticket.device] == gen {
				if s.dirty == nil {
					s.dirty = map[string]bool{}
				}
				s.dirty[ticket.device] = true
			}
			s.mu.Unlock()
		})
		if !admitted {
			s.mu.Lock()
			err := waiterResult(ticket.waiter)
			s.mu.Unlock()
			return err
		}
		// Re-check staleness and revocation after acquiring the write gate so a
		// revoked or superseded snapshot never lands in storage.
		s.mu.Lock()
		_, stillPresent := s.latest[ticket.device]
		genCurrent := stillPresent && s.gen[ticket.device] == gen
		s.mu.Unlock()
		revoked := isRevoked != nil && isRevoked(ticket.device)
		if !genCurrent || revoked {
			release()
			if !stillPresent || revoked {
				s.mu.Lock()
				err := waiterResult(ticket.waiter)
				s.mu.Unlock()
				return err
			}
			continue
		}
		baseCtx := context.Background()
		if first && ctx != nil {
			baseCtx = ctx
		}
		first = false
		err := persist(baseCtx, v)
		release()
		s.mu.Lock()
		for _, w := range s.waiters[ticket.device] {
			if !w.done && gen >= w.wantGen {
				w.done = true
				w.err = err
			}
		}
		s.mu.Unlock()
	}
}
