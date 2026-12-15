package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EnvAsyncEventQueue controls the per-machine ordered asynchronous event queue that decouples
// Peer.Serve's read loop from event DB I/O and callbacks (#18578). Enabled by default;
// set to "0", "false", "off", "no", or "sync" to fall back to synchronous read-loop dispatch.
const EnvAsyncEventQueue = "PERSONA_DEVICES_ASYNC_EVENT_QUEUE"

const (
	defaultEventQueueMaxDepth = 4096
	eventQueueDrainWait       = 3 * time.Second
	eventQueueDropLogEvery    = 5 * time.Second
)

func asyncEventQueueEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvAsyncEventQueue))) {
	case "0", "false", "off", "no", "sync":
		return false
	default:
		return true
	}
}

type queuedMachineEvent struct {
	seq    uint64
	peer   *rpc.Peer
	event  string
	params json.RawMessage
	// listGap: a session-list event queued before this one was evicted, so the manager forgets its copy of the node's
	// list before this one (a sessions.patch applies only to the list just before it, #18637).
	listGap bool
}

// machineEventQueue has one worker per Machine. Peer.Serve enqueues without waiting for
// handlers or space, so frameAck and replies stay responsive. Metrics and usage bypass
// the main FIFO; surviving events retain arrival order within each FIFO.
type machineEventQueue struct {
	machineID string
	handle    func(peer *rpc.Peer, event string, params json.RawMessage)
	logf      func(string, ...any)
	lifecycle context.Context

	maxDepth  int
	drainWait time.Duration

	wake chan struct{}
	done chan struct{}

	dropped     atomic.Int64
	lastDropLog atomic.Int64

	mu       sync.Mutex
	items    []queuedMachineEvent
	usage    []queuedMachineEvent
	metrics  queuedMachineEvent // zero seq is empty; a replacement keeps the slot's original seq
	nextLane eventQueueLane
	seq      uint64        // sequence number of the most recently admitted event
	doneSeq  uint64        // contiguous prefix of handled or evicted events
	progress chan struct{} // closed and replaced after each completed event or exit
	exited   bool

	onListGap      func() // forgets the manager's copy of the node's list (Machine.listBase)
	listGapPending bool   // a list event was evicted with none queued after it: the next one to arrive carries listGap
}

func newMachineEventQueue(m *Machine, handle func(peer *rpc.Peer, event string, params json.RawMessage)) *machineEventQueue {
	lifecycle := m.ctx
	if lifecycle == nil {
		lifecycle = context.Background()
	}
	return &machineEventQueue{
		machineID: m.cfg.ID,
		handle:    handle,
		logf:      m.d.logf,
		lifecycle: lifecycle,
		maxDepth:  defaultEventQueueMaxDepth,
		drainWait: eventQueueDrainWait,
		wake:      make(chan struct{}, 1),
		done:      make(chan struct{}),
		onListGap: m.listBase.forget,
	}
}

// isSessionListEvent: the node's session-list events, each read against the one before it (sessions.patch, #18637).
func isSessionListEvent(event string) bool {
	return event == "sessions.changed" || event == nodeproto.EventSessionsPatch
}

// enqueue handles one event without waiting for the worker. True includes events discarded
// at capacity. False tells the caller to dispatch synchronously after the worker has exited.
func (q *machineEventQueue) enqueue(peer *rpc.Peer, event string, params json.RawMessage) bool {
	cloned := bytes.Clone(params)

	q.mu.Lock()
	if q.exited {
		q.mu.Unlock()
		return false
	}
	ev := queuedMachineEvent{peer: peer, event: event, params: cloned}
	switch event {
	case "metrics":
		ev.seq = q.metrics.seq
		if ev.seq == 0 {
			q.seq++
			ev.seq = q.seq
		}
		q.metrics = ev
	case "usage":
		// Reports can be additive. Keep queued reports in order and reject new
		// arrivals only if usage itself is full; the read loop never waits.
		if len(q.usage) >= q.maxDepth {
			q.recordDropLocked(event)
			q.mu.Unlock()
			return true
		}
		q.seq++
		ev.seq = q.seq
		q.usage = append(q.usage, ev)
	default:
		if len(q.items) >= q.maxDepth && !q.makeRoomLocked(event) {
			q.mu.Unlock()
			return true
		}
		q.seq++
		ev.seq = q.seq
		if q.listGapPending && isSessionListEvent(event) {
			ev.listGap, q.listGapPending = true, false
		}
		q.items = append(q.items, ev)
	}
	q.mu.Unlock()

	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *machineEventQueue) makeRoomLocked(incoming string) bool {
	if len(q.items) == 0 {
		return true
	}
	evictIdx := eventQueueOverflowVictim(q.items, incoming)
	if evictIdx == len(q.items) {
		q.recordDropLocked(incoming)
		return false
	}
	evicted := q.items[evictIdx]
	copy(q.items[evictIdx:], q.items[evictIdx+1:])
	q.items[len(q.items)-1] = queuedMachineEvent{}
	q.items = q.items[:len(q.items)-1]
	if isSessionListEvent(evicted.event) {
		q.markListGapLocked(evictIdx)
	}
	q.recordDropLocked(evicted.event)
	return true
}

func (q *machineEventQueue) recordDropLocked(event string) {
	total := q.dropped.Add(1)
	now := time.Now().UnixNano()
	last := q.lastDropLog.Load()
	if now-last >= eventQueueDropLogEvery.Nanoseconds() && q.lastDropLog.CompareAndSwap(last, now) && q.logf != nil {
		q.logf("[%s] event queue full (%d): dropped %q (total dropped=%d)", q.machineID, q.maxDepth, event, total)
	}
}

// markListGapLocked marks the first session-list event from index i on, the one that came after an evicted list, or
// the next one to arrive when none is queued. A patch read against the list before the evicted one would build a list
// the node never had; forgetting it instead makes the patch ask for the whole list (sessions.resync).
func (q *machineEventQueue) markListGapLocked(i int) {
	for ; i < len(q.items); i++ {
		if isSessionListEvent(q.items[i].event) {
			q.items[i].listGap = true
			return
		}
	}
	q.listGapPending = true
}

func (q *machineEventQueue) notifyProgressLocked() {
	if q.progress != nil {
		close(q.progress)
		q.progress = nil
	}
}

// flush waits for the single worker to reach the enqueue sequence captured at entry,
// for the queue to exit, or for ctx to end. Runs off the read loop (e.g., inside state.load).
func (q *machineEventQueue) flush(ctx context.Context) bool {
	q.mu.Lock()
	mark := q.seq
	for {
		if q.doneSeq >= mark {
			q.mu.Unlock()
			return true
		}
		if q.exited {
			done := q.doneSeq >= mark
			q.mu.Unlock()
			return done
		}
		if q.progress == nil {
			q.progress = make(chan struct{})
		}
		ch := q.progress
		q.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
		q.mu.Lock()
	}
}

func (q *machineEventQueue) popLocked() (queuedMachineEvent, bool) {
	// Visit metrics, usage, then the main FIFO once per round. A ready lane
	// waits for at most one dispatch from each other lane after the current handler.
	for range int(eventQueueLaneCount) {
		lane := q.nextLane
		q.nextLane = (lane + 1) % eventQueueLaneCount
		switch lane {
		case eventQueueMetrics:
			if q.metrics.seq != 0 {
				ev := q.metrics
				q.metrics = queuedMachineEvent{}
				return ev, true
			}
		case eventQueueUsage:
			if len(q.usage) != 0 {
				ev := q.usage[0]
				q.usage[0] = queuedMachineEvent{}
				q.usage = q.usage[1:]
				return ev, true
			}
		case eventQueueMain:
			if len(q.items) != 0 {
				ev := q.items[0]
				copy(q.items, q.items[1:])
				q.items[len(q.items)-1] = queuedMachineEvent{}
				q.items = q.items[:len(q.items)-1]
				return ev, true
			}
		}
	}
	q.nextLane = eventQueueMetrics
	return queuedMachineEvent{}, false
}

func (q *machineEventQueue) run() {
	defer func() {
		q.mu.Lock()
		q.exited = true
		q.notifyProgressLocked()
		q.mu.Unlock()
		close(q.done)
	}()

	for {
		q.mu.Lock()
		ev, ok := q.popLocked()
		if !ok {
			if q.lifecycle.Err() != nil {
				q.exited = true
				q.notifyProgressLocked()
				q.mu.Unlock()
				return
			}
			q.mu.Unlock()
			select {
			case <-q.wake:
				continue
			case <-q.lifecycle.Done():
				q.drain()
				return
			}
		}
		q.mu.Unlock()

		q.dispatch(ev)
		if q.lifecycle.Err() != nil {
			q.drain()
			return
		}
	}
}

func (q *machineEventQueue) dispatch(ev queuedMachineEvent) {
	if ev.listGap && q.onListGap != nil {
		q.onListGap()
	}
	q.handle(ev.peer, ev.event, ev.params)
	q.mu.Lock()
	// The worker just finished the only in-flight event. Each lane's head
	// bounds the completed prefix, even if the worker handled newer events first.
	q.doneSeq = q.seq
	if q.metrics.seq != 0 {
		q.doneSeq = min(q.doneSeq, q.metrics.seq-1)
	}
	if len(q.usage) != 0 {
		q.doneSeq = min(q.doneSeq, q.usage[0].seq-1)
	}
	if len(q.items) != 0 {
		q.doneSeq = min(q.doneSeq, q.items[0].seq-1)
	}
	q.notifyProgressLocked()
	q.mu.Unlock()
}

func (q *machineEventQueue) drain() {
	deadline := time.Now().Add(q.drainWait)
	for {
		q.mu.Lock()
		if time.Now().Before(deadline) {
			if ev, ok := q.popLocked(); ok {
				q.mu.Unlock()
				q.dispatch(ev)
				continue
			}
		}
		// Release any backlog left at the deadline without marking it complete.
		q.items, q.usage, q.metrics = nil, nil, queuedMachineEvent{}
		q.exited = true
		q.notifyProgressLocked()
		q.mu.Unlock()
		return
	}
}

func (q *machineEventQueue) waitDone(limit time.Duration) bool {
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-q.done:
		return true
	case <-t.C:
		return false
	}
}

// dispatchPeerEvent handles a non-restarting event arriving on peer's read loop.
// Tunnel stream events stay on the O(1) in-memory fast path; all other events go through the
// per-machine ordered asynchronous event queue when enabled and m.ctx is active.
func (m *Machine) dispatchPeerEvent(peer *rpc.Peer, event string, params json.RawMessage) {
	if m.onNetStreamEvent(event, params) {
		return // tunnel stream events stay on the O(1) in-memory bridge path
	}
	if peer != nil {
		select {
		case <-peer.Done():
			return
		default:
		}
	}
	if !asyncEventQueueEnabled() || m.ctx == nil {
		m.runPeerEventSync(peer, event, params)
		return
	}
	q := m.ensureEventQueue()
	if q.enqueue(peer, event, params) {
		return
	}
	// Shutdown window after queue exit: preserve legacy bounded synchronous fallback.
	m.runPeerEventSync(peer, event, params)
}

func (m *Machine) runPeerEventSync(peer *rpc.Peer, event string, params json.RawMessage) {
	m.eventRetire.Lock()
	defer m.eventRetire.Unlock()
	if peer != nil {
		select {
		case <-peer.Done():
			return
		default:
		}
	}
	m.onEvent(event, params)
}

func (m *Machine) handleQueuedPeerEvent(peer *rpc.Peer, event string, params json.RawMessage) {
	if peer != nil && event != "state.put" {
		select {
		case <-peer.Done():
			return
		default:
		}
	}
	m.onEvent(event, params)
}

func (m *Machine) ensureEventQueue() *machineEventQueue {
	m.eventQueueOnce.Do(func() {
		q := newMachineEventQueue(m, m.handleQueuedPeerEvent)
		m.eventQueueMu.Lock()
		m.eventQueue = q
		m.eventQueueMu.Unlock()
		m.d.workers.Add(1)
		go func() {
			defer m.d.workers.Done()
			q.run()
		}()
	})
	m.eventQueueMu.Lock()
	q := m.eventQueue
	m.eventQueueMu.Unlock()
	return q
}

// awaitQueuedEvents is the state.load flush barrier: it waits until all events enqueued on this
// Machine before state.load began (including any state.put behind a slower event) have been
// processed by the event queue worker, bounded by one Store wait budget.
func (m *Machine) awaitQueuedEvents(ctx context.Context) {
	m.eventQueueMu.Lock()
	q := m.eventQueue
	m.eventQueueMu.Unlock()
	if q == nil {
		return
	}
	wait := m.storeWait
	if wait <= 0 {
		wait = nodeStoreWait
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	q.flush(wctx)
}
