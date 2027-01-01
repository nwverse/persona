package previeworigin

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// RTCConnectTimeout bounds how long the reference state machine may stay in connecting while ICE/peer negotiation
// completes before it falls back to the Phase 1 CDP stream (RFC #51948 Track B: 4 s ICE timeout). This model is
// the reference implementation only; the timeout is enforced at runtime once a later slice wires the machine into
// the negotiation owner.
const RTCConnectTimeout = 4 * time.Second

// RTCCloseReason is the terminal reason once the transport is closed.
const RTCCloseReason = "closed"

// RTCState is a preview transport state from the closed set idle, connecting, webrtc, degraded_cdp and closed.
type RTCState = nodeproto.PreviewRTCState

const (
	// RTCStateIdle is the initial state before any negotiation starts (or degraded_cdp when the node lacks
	// PreviewWebRTCV1).
	RTCStateIdle = nodeproto.PreviewRTCStateIdle
	// RTCStateConnecting is waiting for ICE/peer negotiation, bounded by the connect timeout.
	RTCStateConnecting = nodeproto.PreviewRTCStateConnecting
	// RTCStateWebRTC is the established WebRTC media/DataChannel transport.
	RTCStateWebRTC = nodeproto.PreviewRTCStateWebRTC
	// RTCStateDegradedCDP is the permanent fallback to the Phase 1 CDP screencast stream.
	RTCStateDegradedCDP = nodeproto.PreviewRTCStateDegradedCDP
	// RTCStateClosed is the terminal closed state.
	RTCStateClosed = nodeproto.PreviewRTCStateClosed
)

// rtcEventConnected is the internal event that the peer connection became established.
const rtcEventConnected = "connected"

// rtcOptions configures a new RTC machine.
type rtcOptions struct {
	// Capable reports whether both the hub and the node support PreviewWebRTCV1. When false the machine starts in
	// degraded_cdp with reason capability_absent and never enters connecting or webrtc.
	Capable bool
	// Timeout bounds the connecting state; zero or negative uses RTCConnectTimeout.
	Timeout time.Duration
}

// RTCOptions configures a new RTC machine.
type RTCOptions = rtcOptions

// rtcStep is the result of one state machine operation. From and To are the states around the call, Accepted says
// whether a signal's (epoch, generation) pair was fresh and applied, Changed says whether the state changed, and
// Reason is the current fallback/close reason when any.
type rtcStep struct {
	From       RTCState
	To         RTCState
	Accepted   bool
	Changed    bool
	Reason     string
	Epoch      uint64
	Generation uint64
}

// RTCStep is the result of one state machine operation.
type RTCStep = rtcStep

// rtcSnapshot is an atomic read of the machine state.
type rtcSnapshot struct {
	State      RTCState
	Reason     string
	Epoch      uint64
	Generation uint64
}

// RTCSnapshot is an atomic read of the machine state.
type RTCSnapshot = rtcSnapshot

// rtcMachine is the pure, event-driven WebRTC transport/fallback reference state machine verified by property
// tests. The Hub runtime does not instantiate it yet: previewRTCSignal is a stateless
// validation and capability-routing relay, so the 4 s timeout and stale-signal rejection take effect only once a
// later slice wires this machine into the negotiation owner. It has no timers, goroutines or channels of its own:
// time is injected, a caller arms its timer from Deadline() and calls Tick at the deadline, every operation is
// bounded and non-blocking, and Close is idempotent, so a state transition can never deadlock. State rank only
// moves forward (idle < connecting < webrtc < degraded_cdp < closed), degraded_cdp is a one-way fallback, and any
// signal whose (epoch, generation) pair is not strictly newer than the last accepted pair is rejected without
// changing state. A mutex makes concurrent calls race-free without holding it across any I/O.
type rtcMachine struct {
	mu         sync.Mutex
	state      RTCState
	reason     string
	epoch      uint64
	generation uint64
	timeout    time.Duration
	deadline   time.Time
	now        time.Time
	hasTime    bool
}

// RTCMachine is the property-tested reference WebRTC transport/fallback state machine. Runtime wiring into the Hub
// or node negotiation owner lands in a later slice.
type RTCMachine = rtcMachine

// NewRTCMachine returns a machine in idle when capable (or degraded_cdp with capability_absent when the node does
// not support WebRTC).
func NewRTCMachine(opts RTCOptions) *RTCMachine {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = RTCConnectTimeout
	}
	m := &rtcMachine{state: RTCStateIdle, timeout: timeout}
	if !opts.Capable {
		m.state = RTCStateDegradedCDP
		m.reason = string(RTCFallbackCapabilityAbsent)
	}
	return m
}

// Offer applies a client offer, starting the bounded connecting state from idle.
func (m *rtcMachine) Offer(at time.Time, epoch, generation uint64) RTCStep {
	return m.signal(at, epoch, generation, RTCSignalOffer, "")
}

// Answer applies an answer, starting the bounded connecting state from idle.
func (m *rtcMachine) Answer(at time.Time, epoch, generation uint64) RTCStep {
	return m.signal(at, epoch, generation, RTCSignalAnswer, "")
}

// Candidate applies one trickle ICE candidate while connecting or connected.
func (m *rtcMachine) Candidate(at time.Time, epoch, generation uint64) RTCStep {
	return m.signal(at, epoch, generation, RTCSignalCandidate, "")
}

// Connected records that ICE/peer negotiation completed and moves idle/connecting to webrtc.
func (m *rtcMachine) Connected(at time.Time, epoch, generation uint64) RTCStep {
	return m.signal(at, epoch, generation, rtcEventConnected, "")
}

// Degrade applies an explicit fallback to the Phase 1 CDP stream. An unknown or empty reason is normalized to
// "error"; once degraded_cdp the first reason is kept.
func (m *rtcMachine) Degrade(at time.Time, epoch, generation uint64, reason string) RTCStep {
	return m.signal(at, epoch, generation, RTCSignalDegrade, reason)
}

// Tick advances the injected clock and applies the bounded connect timeout without an event in the reference model.
// A runtime that owns the machine arms its timer from Deadline() while connecting; any later operation also applies
// the timeout.
func (m *rtcMachine) Tick(at time.Time) RTCStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	from := m.state
	m.advanceLocked(at)
	return RTCStep{From: from, To: m.state, Accepted: true, Changed: from != m.state, Reason: m.reason, Epoch: m.epoch, Generation: m.generation}
}

// Close moves any state to closed and is idempotent: later calls leave the state closed.
func (m *rtcMachine) Close() RTCStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	from := m.state
	if m.state != RTCStateClosed {
		m.state = RTCStateClosed
		m.reason = RTCCloseReason
		m.deadline = time.Time{}
	}
	return RTCStep{From: from, To: m.state, Accepted: true, Changed: from != m.state, Reason: m.reason, Epoch: m.epoch, Generation: m.generation}
}

// State returns the current state.
func (m *rtcMachine) State() RTCState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// Reason returns the current fallback/close reason, or "" when none.
func (m *rtcMachine) Reason() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reason
}

// Epoch returns the last accepted epoch.
func (m *rtcMachine) Epoch() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.epoch
}

// Generation returns the last accepted generation within Epoch.
func (m *rtcMachine) Generation() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.generation
}

// Deadline returns the bounded connect deadline while connecting.
func (m *rtcMachine) Deadline() (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != RTCStateConnecting || !m.hasTime {
		return time.Time{}, false
	}
	return m.deadline, true
}

// Snapshot returns state, reason, epoch and generation atomically.
func (m *rtcMachine) Snapshot() RTCSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return RTCSnapshot{State: m.state, Reason: m.reason, Epoch: m.epoch, Generation: m.generation}
}

func (m *rtcMachine) signal(at time.Time, epoch, generation uint64, kind nodeproto.PreviewRTCSignalKind, reason string) RTCStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	from := m.state
	m.advanceLocked(at)
	accepted := false
	if m.state != RTCStateClosed && rtcPairsFresher(epoch, generation, m.epoch, m.generation) {
		accepted = true
		m.epoch, m.generation = epoch, generation
		switch kind {
		case RTCSignalOffer, RTCSignalAnswer:
			if m.state == RTCStateIdle {
				m.state = RTCStateConnecting
				m.reason = ""
				m.deadline = m.now.Add(m.timeout)
			}
		case RTCSignalCandidate:
			// Trickle ICE only continues an existing negotiation; a candidate alone never starts one.
		case rtcEventConnected:
			if m.state == RTCStateIdle || m.state == RTCStateConnecting {
				m.state = RTCStateWebRTC
				m.reason = ""
				m.deadline = time.Time{}
			}
		case RTCSignalDegrade:
			if m.state != RTCStateDegradedCDP {
				r := reason
				if !nodeproto.PreviewRTCDegradeReason(r).Valid() {
					r = string(RTCFallbackError)
				}
				m.state = RTCStateDegradedCDP
				m.reason = r
				m.deadline = time.Time{}
			}
		}
	}
	return RTCStep{From: from, To: m.state, Accepted: accepted, Changed: from != m.state, Reason: m.reason, Epoch: m.epoch, Generation: m.generation}
}

// advanceLocked clamps time to be monotonic and applies the bounded connect timeout. Caller holds mu.
func (m *rtcMachine) advanceLocked(at time.Time) {
	if !m.hasTime {
		m.now = at
		m.hasTime = true
	} else if at.After(m.now) {
		m.now = at
	}
	if m.state == RTCStateConnecting && !m.now.Before(m.deadline) {
		m.state = RTCStateDegradedCDP
		m.reason = string(RTCFallbackICETimeout)
		m.deadline = time.Time{}
	}
}

// rtcStateRank orders states so rank never decreases across transitions.
func rtcStateRank(state RTCState) int {
	switch state {
	case RTCStateIdle:
		return 0
	case RTCStateConnecting:
		return 1
	case RTCStateWebRTC:
		return 2
	case RTCStateDegradedCDP:
		return 3
	case RTCStateClosed:
		return 4
	}
	return -1
}

// rtcPairsFresher reports whether (epoch, generation) is strictly newer lexicographically.
func rtcPairsFresher(epoch, generation, lastEpoch, lastGeneration uint64) bool {
	if epoch == 0 || generation == 0 {
		return false
	}
	return epoch > lastEpoch || epoch == lastEpoch && generation > lastGeneration
}
