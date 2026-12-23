package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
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
	defaultEventQueueMaxBytes = 16 << 20 // combined pending payloads per machine, excluding the worker
	defaultUsageQueueMaxDepth = 4096
	eventQueueDrainWait       = 3 * time.Second
	eventQueueDropLogEvery    = 5 * time.Second
)

const (
	eventLaneMetrics uint8 = iota
	eventLaneUsage
	eventLaneSession
	eventLaneCount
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
	seq uint64
	// barrierSeq is the earliest enqueue sequence represented by this entry so flush waits until
	// every event at or before its mark has completed, even across lanes or coalesced metrics.
	barrierSeq uint64
	peer       *rpc.Peer
	mgrEpoch   uint64
	event      string
	params     json.RawMessage
	// listGap: a session-list event queued before this one was evicted, so the manager forgets its copy of the node's
	// list before this one (a sessions.patch applies only to the list just before it, #18637).
	listGap bool
	resync  bool // ordered recovery in place of an evicted whole list
}

// machineEventQueue is a single-consumer multi-lane queue owned by one Machine. Peer.Serve enqueues
// incoming node events without database I/O. Only saturation with no safe victim
// backpressures the reader until the worker can take the event directly. One worker
// goroutine per Machine serves three lanes fairly:
//   - metrics: latest-wins 1-slot health readings so a busy device never drops or delays current health;
//   - usage: dedicated ordered FIFO lane so usage reports are never evicted by session load;
//   - session/general: bounded FIFO lane with snapshot coalescing and list-gap tracking.
type machineEventQueue struct {
	machineID   string
	handle      func(peer *rpc.Peer, event string, params json.RawMessage)
	handleEpoch func(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage)
	logf        func(string, ...any)
	lifecycle   context.Context

	maxBytes      int
	maxDepth      int
	usageMaxDepth int
	drainWait     time.Duration

	wake chan struct{}
	done chan struct{}

	dropped     atomic.Int64
	lastDropLog atomic.Int64

	mu                   sync.Mutex
	direct               chan queuedMachineEvent // reserved after all three lanes, before any later admission
	queuedBytes          int
	itemsPeak, usagePeak int
	coalesced, pressure  uint64
	abandonedSeq         uint64 // first event left unfinished when the drain deadline expired
	hasMetrics           bool
	pendingMetrics       queuedMachineEvent
	usageItems           []queuedMachineEvent
	items                []queuedMachineEvent
	nextLane             uint8
	seq                  uint64        // sequence number of the most recently enqueued event
	inFlightSeq          uint64        // barrierSeq of the single event currently in flight (0 when idle)
	progress             chan struct{} // closed and replaced after each completed event or exit
	exited               bool

	canResync      func(*rpc.Peer) bool
	onResync       func()
	onListGap      func() // forgets the manager's copy of the node's list (Machine.listBase)
	listGapPending bool   // a list event was evicted with none queued after it: the next one to arrive carries listGap
}

func newMachineEventQueue(m *Machine, handle func(peer *rpc.Peer, event string, params json.RawMessage)) *machineEventQueue {
	lifecycle := m.ctx
	if lifecycle == nil {
		lifecycle = context.Background()
	}
	return &machineEventQueue{
		machineID:     m.cfg.ID,
		handle:        handle,
		logf:          m.d.logf,
		lifecycle:     lifecycle,
		maxDepth:      defaultEventQueueMaxDepth,
		maxBytes:      defaultEventQueueMaxBytes,
		usageMaxDepth: defaultUsageQueueMaxDepth,
		drainWait:     eventQueueDrainWait,
		wake:          make(chan struct{}, 1),
		done:          make(chan struct{}),
		onListGap:     m.listBase.forget,
		onResync:      m.resyncSessionList,
		canResync:     m.canResyncSessionList,
	}
}

// isHealthMetricsEvent marks device health readings, kept in a dedicated latest-wins slot (#32292).
func isHealthMetricsEvent(event string) bool {
	return event == "metrics"
}

// isUsageReportEvent marks ordered device usage reports, kept in a dedicated FIFO lane (#32292).
func isUsageReportEvent(event string) bool {
	return event == "usage"
}

// isSessionListEvent: the node's session-list events, each read against the one before it (sessions.patch, #18637).
func isSessionListEvent(event string) bool {
	return event == "sessions.changed" || event == nodeproto.EventSessionsPatch
}

func (q *machineEventQueue) sessionLimitLocked() int {
	if q.maxDepth <= 0 {
		return defaultEventQueueMaxDepth
	}
	return q.maxDepth
}

func (q *machineEventQueue) usageLimitLocked() int {
	if q.usageMaxDepth <= 0 {
		return defaultUsageQueueMaxDepth
	}
	return q.usageMaxDepth
}

// enqueue never waits for the worker. False means the caller still owns the
// event and must hand it to the worker or use the shutdown fallback.
func (q *machineEventQueue) enqueue(peer *rpc.Peer, event string, params json.RawMessage) bool {
	return q.enqueueWithEpoch(peer, 0, event, params)
}

func (q *machineEventQueue) enqueueWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.exited || q.direct != nil {
		return false
	}
	limit := q.maxBytes
	if limit <= 0 {
		limit = defaultEventQueueMaxBytes
	}
	// A single oversized message cannot be recovered by asking for the same
	// list again. Transfer it directly without making a queued copy.
	if len(params) > limit {
		return q.backpressureLocked(event)
	}
	ev := queuedMachineEvent{seq: q.seq + 1, barrierSeq: q.seq + 1, peer: peer, mgrEpoch: mgrEpoch, event: event, params: params}
	var replace *queuedMachineEvent
	switch {
	case isHealthMetricsEvent(event):
		if q.hasMetrics {
			replace = &q.pendingMetrics
		}
	case isUsageReportEvent(event):
		if len(q.usageItems) >= q.usageLimitLocked() {
			return q.backpressureLocked(event)
		}
	default:
		n := len(q.items)
		if n > 0 && q.items[n-1].seq == q.seq && q.items[n-1].replaceableBy(ev) {
			replace = &q.items[n-1]
		} else if limit := q.sessionLimitLocked(); n >= limit {
			i := eventQueueOverflowVictim(q.items, event)
			if i < 0 {
				return q.backpressureLocked(event)
			}
			victim := q.items[i]
			q.items = removeQueuedEvent(q.items, i, &q.itemsPeak)
			q.queuedBytes -= len(victim.params)
			q.markListGapLocked(i)
			q.recordDropLocked(victim.event, limit)
		}
	}
	delta := len(params)
	if replace != nil {
		ev.barrierSeq, ev.listGap = replace.barrierSeq, replace.listGap
		delta -= len(replace.params)
	}
	if q.queuedBytes+delta > limit {
		q.releaseSnapshotsLocked(delta, limit, replace)
		if q.queuedBytes+delta > limit {
			if !q.canRecoverLocked(ev) {
				return q.backpressureLocked(event)
			}
			delta -= len(ev.params)
			ev.params, ev.peer, ev.resync = nil, nil, true
			q.recordDropLocked(event, limit)
		}
	}
	ev.params = bytes.Clone(ev.params)
	q.queuedBytes += delta
	q.seq = ev.seq
	switch {
	case replace != nil:
		*replace = ev
		q.coalesced++
	case isHealthMetricsEvent(event):
		q.pendingMetrics, q.hasMetrics = ev, true
	case isUsageReportEvent(event):
		q.usageItems = append(q.usageItems, ev)
	default:
		if q.listGapPending && isSessionListEvent(event) {
			ev.listGap, q.listGapPending = true, false
		}
		q.items = append(q.items, ev)
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *machineEventQueue) canRecoverLocked(ev queuedMachineEvent) bool {
	return ev.fullList() && q.onResync != nil && q.canResync != nil && q.canResync(ev.peer)
}

// Keep the sequence and flush barrier in place. The worker invalidates the
// patch base at exactly this point and asks for a whole list even if no more
// events arrive. A queued patch can never apply to the preceding stale list.
func (q *machineEventQueue) releaseSnapshotsLocked(delta, limit int, replace *queuedMachineEvent) {
	for i := range q.items {
		ev := &q.items[i]
		if ev == replace || !q.canRecoverLocked(*ev) {
			continue
		}
		q.queuedBytes -= len(ev.params)
		ev.params, ev.peer, ev.resync = nil, nil, true
		q.recordDropLocked(ev.event, limit)
		if q.queuedBytes+delta <= limit {
			return
		}
	}
}

func (q *machineEventQueue) backpressureLocked(event string) bool {
	q.pressure++
	if q.logf != nil && (q.pressure == 1 || q.pressure%256 == 0) {
		q.logf("[%s] event queue saturated (%d bytes): direct handoff for %q (total=%d, coalesced=%d)", q.machineID, q.queuedBytes, event, q.pressure, q.coalesced)
	}
	return false
}

func (q *machineEventQueue) recordDropLocked(event string, limit int) {
	total := q.dropped.Add(1)
	now := time.Now().UnixNano()
	last := q.lastDropLog.Load()
	if now-last >= eventQueueDropLogEvery.Nanoseconds() && q.lastDropLog.CompareAndSwap(last, now) && q.logf != nil {
		q.logf("[%s] event queue full (limit=%d, queued bytes=%d): dropped %q (total dropped=%d), coalesced=%d", q.machineID, limit, q.queuedBytes, event, total, q.coalesced)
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

func (q *machineEventQueue) emptyLocked() bool {
	return q.direct == nil && !q.hasMetrics && len(q.usageItems) == 0 && len(q.items) == 0
}

func (q *machineEventQueue) doneUpToLocked(mark uint64) bool {
	if q.direct != nil && q.seq <= mark {
		return false
	}
	if q.abandonedSeq != 0 && q.abandonedSeq <= mark {
		return false
	}
	if q.inFlightSeq != 0 && q.inFlightSeq <= mark {
		return false
	}
	if q.hasMetrics && q.pendingMetrics.barrierSeq <= mark {
		return false
	}
	if len(q.usageItems) > 0 && q.usageItems[0].barrierSeq <= mark {
		return false
	}
	if len(q.items) > 0 && q.items[0].barrierSeq <= mark {
		return false
	}
	return true
}

// flush waits for the single worker to complete every surviving event enqueued at or before entry,
// for the queue to exit, or for ctx to end. Runs off the read loop (e.g., inside state.load).
func (q *machineEventQueue) flush(ctx context.Context) bool {
	q.mu.Lock()
	mark := q.seq
	for {
		if q.doneUpToLocked(mark) {
			q.mu.Unlock()
			return true
		}
		if q.exited {
			done := q.doneUpToLocked(mark)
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

// A head pop clears one slot without moving the backlog. Track capacity
// before reslicing because the consumed prefix still pins the whole array.
func removeQueuedEvent(items []queuedMachineEvent, i int, peak *int) []queuedMachineEvent {
	*peak = max(*peak, cap(items))
	if i == 0 {
		items[0] = queuedMachineEvent{}
		items = items[1:]
	} else {
		items = slices.Delete(items, i, i+1)
	}
	if len(items) == 0 {
		*peak = 0
		return nil
	}
	if *peak >= 64 && len(items) <= *peak/4 {
		smaller := make([]queuedMachineEvent, len(items), len(items)*2)
		copy(smaller, items)
		clear(items)
		*peak = cap(smaller)
		return smaller
	}
	return items
}

func (q *machineEventQueue) popLocked() (queuedMachineEvent, bool) {
	for i := uint8(0); i < eventLaneCount; i++ {
		lane := (q.nextLane + i) % eventLaneCount
		switch lane {
		case eventLaneMetrics:
			if q.hasMetrics {
				ev := q.pendingMetrics
				q.pendingMetrics = queuedMachineEvent{}
				q.hasMetrics = false
				q.nextLane = eventLaneUsage
				q.queuedBytes -= len(ev.params)
				q.inFlightSeq = ev.barrierSeq
				return ev, true
			}
		case eventLaneUsage:
			if len(q.usageItems) > 0 {
				ev := q.usageItems[0]
				q.usageItems = removeQueuedEvent(q.usageItems, 0, &q.usagePeak)
				q.nextLane = eventLaneSession
				q.queuedBytes -= len(ev.params)
				q.inFlightSeq = ev.barrierSeq
				return ev, true
			}
		case eventLaneSession:
			if len(q.items) > 0 {
				ev := q.items[0]
				q.items = removeQueuedEvent(q.items, 0, &q.itemsPeak)
				q.nextLane = eventLaneMetrics
				q.queuedBytes -= len(ev.params)
				q.inFlightSeq = ev.barrierSeq
				return ev, true
			}
		}
	}
	if q.direct != nil {
		// The sender has released mu and needs no lock to transfer ownership.
		ev := <-q.direct
		q.direct = nil
		ev.seq, ev.barrierSeq, q.inFlightSeq = q.seq, q.seq, q.seq
		if q.listGapPending && isSessionListEvent(ev.event) {
			ev.listGap, q.listGapPending = true, false
		}
		q.nextLane = eventLaneMetrics
		return ev, true
	}
	return queuedMachineEvent{}, false
}

// Reserve one sequence for an event that cannot be queued or replayed.
// Its bytes stay with the producer until the worker takes it. No producer
// can pass the reservation, and flush sees it even before the transfer.
// RPC passes an independently retainable payload (envelopeDecoder.field),
// so an oversized frame transfers directly without a second large copy.
func (q *machineEventQueue) handoff(ev queuedMachineEvent) bool {
	q.mu.Lock()
	for q.direct != nil && !q.exited {
		if q.progress == nil {
			q.progress = make(chan struct{})
		}
		ch := q.progress
		q.mu.Unlock()
		<-ch
		q.mu.Lock()
	}
	if q.exited {
		q.mu.Unlock()
		return false
	}
	ch := make(chan queuedMachineEvent)
	q.seq++
	q.direct = ch
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	select {
	case ch <- ev:
		return true
	case <-q.done:
		return false
	}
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
	if ev.resync {
		q.onResync()
	} else if q.handleEpoch != nil {
		q.handleEpoch(ev.peer, ev.mgrEpoch, ev.event, ev.params)
	} else {
		q.handle(ev.peer, ev.event, ev.params)
	}
	q.mu.Lock()
	if q.inFlightSeq == ev.barrierSeq {
		q.inFlightSeq = 0
	}
	q.notifyProgressLocked()
	q.mu.Unlock()
}

func (q *machineEventQueue) drain() {
	wait := q.drainWait
	if wait <= 0 {
		wait = eventQueueDrainWait
	}
	deadline := time.Now().Add(wait)
	for {
		q.mu.Lock()
		if q.emptyLocked() || !time.Now().Before(deadline) {
			// A pending sender still owns its event and uses the shutdown
			// fallback when done closes.
			if q.direct != nil {
				q.abandonedSeq = q.seq
				q.direct = nil
			}
			remaining := len(q.items) + len(q.usageItems)
			if q.hasMetrics {
				remaining++
			}
			if remaining > 0 {
				q.dropped.Add(int64(remaining))
				if q.logf != nil {
					q.logf("[%s] event queue drain expired with %d events (%d bytes) unfinished", q.machineID, remaining, q.queuedBytes)
				}
			}
			for !q.emptyLocked() {
				ev, _ := q.popLocked()
				if q.abandonedSeq == 0 || ev.barrierSeq < q.abandonedSeq {
					q.abandonedSeq = ev.barrierSeq
				}
			}
			q.inFlightSeq = 0
			q.exited = true
			q.notifyProgressLocked()
			q.mu.Unlock()
			return
		}
		ev, _ := q.popLocked()
		q.mu.Unlock()
		q.dispatch(ev)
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
	m.dispatchPeerEventWithEpoch(peer, 0, event, params)
}

func (m *Machine) dispatchPeerEventWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	if m.onNetStreamEvent(event, params) {
		return // tunnel stream events stay on the O(1) in-memory bridge path
	}
	if peer != nil {
		select {
		case <-peer.Done():
			return
		default:
		}
		if mgrEpoch == 0 {
			m.mu.Lock()
			if m.peer == peer {
				mgrEpoch = m.connEpoch.Load()
			}
			m.mu.Unlock()
		}
	}
	if !asyncEventQueueEnabled() || m.ctx == nil {
		m.runPeerEventSyncWithEpoch(peer, mgrEpoch, event, params)
		return
	}
	q := m.ensureEventQueue()
	if q.enqueueWithEpoch(peer, mgrEpoch, event, params) {
		return
	}
	if q.handoff(queuedMachineEvent{peer: peer, mgrEpoch: mgrEpoch, event: event, params: params}) {
		return
	}
	// Shutdown window after queue exit: preserve legacy bounded synchronous fallback.
	m.runPeerEventSyncWithEpoch(peer, mgrEpoch, event, params)
}

func (m *Machine) runPeerEventSync(peer *rpc.Peer, event string, params json.RawMessage) {
	m.runPeerEventSyncWithEpoch(peer, 0, event, params)
}

func (m *Machine) runPeerEventSyncWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	m.eventRetire.Lock()
	defer m.eventRetire.Unlock()
	if peer != nil {
		select {
		case <-peer.Done():
			return
		default:
		}
	}
	m.dispatchCheckedEventWithEpoch(peer, mgrEpoch, event, params)
}

func (m *Machine) handleQueuedPeerEvent(peer *rpc.Peer, event string, params json.RawMessage) {
	m.handleQueuedPeerEventWithEpoch(peer, 0, event, params)
}

func (m *Machine) handleQueuedPeerEventWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	if peer != nil && event != "state.put" {
		select {
		case <-peer.Done():
			return
		default:
		}
	}
	m.dispatchCheckedEventWithEpoch(peer, mgrEpoch, event, params)
}

func (m *Machine) dispatchCheckedEventWithEpoch(peer *rpc.Peer, mgrEpoch uint64, event string, params json.RawMessage) {
	switch event {
	case "metrics":
		if m.stopped() {
			return
		}
		epoch := mgrEpoch
		if peer != nil {
			m.mu.Lock()
			curPeer, curEpoch := m.peer, m.connEpoch.Load()
			m.mu.Unlock()
			if curPeer != peer {
				return
			}
			if epoch == 0 {
				epoch = curEpoch
			}
		}
		m.d.onMetricsForEpoch(m.cfg.ID, epoch, params)
		m.forgetIfStopped()
		return
	case "state.put":
		epoch := mgrEpoch
		if epoch == 0 && peer != nil {
			m.mu.Lock()
			if m.peer == peer {
				epoch = m.connEpoch.Load()
			}
			m.mu.Unlock()
		}
		m.onStatePutForEpoch(epoch, params)
		return
	}
	m.onEvent(event, params)
}

func (m *Machine) ensureEventQueue() *machineEventQueue {
	m.eventQueueOnce.Do(func() {
		q := newMachineEventQueue(m, m.handleQueuedPeerEvent)
		q.handleEpoch = m.handleQueuedPeerEventWithEpoch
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
