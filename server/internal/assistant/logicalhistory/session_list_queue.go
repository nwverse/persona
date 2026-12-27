package logicalhistory

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/proto"
)

type sessionListEvent struct {
	machine    string
	list       []proto.Session
	conn       time.Time
	generation *byte
	at         time.Time
	revision   uint64
	listed     bool
	complete   bool
}

// sessionListQueue keeps every event for a machine in arrival order with one drain task per machine. While a drain is
// running, its follow-up drain is appended to the fleet queue's in-order callbacks instead of sending to the shared
// channel. This preserves working/done boundaries and cannot deadlock a full queue.
type sessionListQueue struct {
	mu        sync.Mutex
	pending   map[string][]sessionListEvent
	scheduled map[string]bool
	wg        sync.WaitGroup
}

func (q *sessionListQueue) Put(event sessionListEvent, enqueue func(func()), handle func(sessionListEvent)) {
	q.mu.Lock()
	if q.pending == nil {
		q.pending = map[string][]sessionListEvent{}
		q.scheduled = map[string]bool{}
	}
	machine := event.machine
	q.pending[machine] = append(q.pending[machine], event)
	q.wg.Add(1)
	if q.scheduled[machine] {
		q.mu.Unlock()
		return
	}
	q.scheduled[machine] = true
	q.mu.Unlock()
	// The first send comes from the device event worker. Hand it to a sender goroutine so a full fleet channel cannot
	// block the node reader; the scheduled flag keeps later events in the same FIFO drain. Once the drain runs on the
	// fleet worker, follow-up drains use its worker-only in-order callback path, which cannot self-block on a full
	// channel.
	go enqueue(func() { q.drain(machine, enqueue, handle) })
}

func (q *sessionListQueue) drain(machine string, enqueue func(func()), handle func(sessionListEvent)) {
	q.mu.Lock()
	events := q.pending[machine]
	if len(events) == 0 {
		q.scheduled[machine] = false
		q.mu.Unlock()
		return
	}
	event := events[0]
	q.pending[machine] = events[1:]
	q.mu.Unlock()

	handle(event)
	q.wg.Done()

	q.mu.Lock()
	if len(q.pending[machine]) == 0 {
		q.scheduled[machine] = false
		q.mu.Unlock()
		return
	}
	q.mu.Unlock()
	// The fleet queue recognizes this call as running on its worker and runs the next drain after handle returns,
	// before any task already waiting in the channel.
	enqueue(func() { q.drain(machine, enqueue, handle) })
}

// currentConnection reports the connection identity and whether this connection has supplied a list.
func currentConnection(devs ports.Devices, machine string) (time.Time, *byte, bool, bool) {
	if devs == nil {
		return time.Time{}, nil, false, false
	}
	conn := devs.ConnectedAt(machine)
	generation := (*byte)(nil)
	listed := true
	if shown, ok := devs.Shown(machine); ok {
		generation = shown.Generation
		listed = shown.Listed
	}
	return conn, generation, listed, true
}

func sameConnection(event sessionListEvent, devs ports.Devices, machine string) bool {
	conn, generation, _, _ := currentConnection(devs, machine)
	if !event.conn.Equal(conn) && (!event.conn.IsZero() || !conn.IsZero()) {
		return false
	}
	if event.generation != nil && generation != nil && event.generation != generation {
		return false
	}
	return true
}

// Wait blocks until every queued event has been projected. Tests use it instead of sleeping.
func (q *sessionListQueue) Wait() { q.wg.Wait() }

// WaitSessionLists synchronizes tests with the asynchronous session-list projection.
func (s *Component) WaitSessionLists() { s.sessionLists.Wait() }
