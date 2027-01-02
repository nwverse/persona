package nodescreen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The node-side WebRTC peer behind preview.rtc.signal (RFC #51948 Track B). One pion/webrtc/v4
// PeerConnection is managed per (session, tab) inside the screen-share module's per-node Service. The manager keeps
// per-session strictly monotonic (epoch, generation) ordering, bounds peers and candidates, enforces the 4 s
// connect timeout into a one-way degraded_cdp fallback, and tears every peer down on an explicit degrade, on tab
// close (through PreviewInputBridge) and on Service.EndAll(). Each peer runs a small actor goroutine: no mutex is
// held across blocking Pion or network operations, and Close never waits for an in-flight signaling command, so
// concurrent signaling, tab close and EndAll cannot deadlock.

const (
	rtcSignalMaxSDP       = 32 << 10
	rtcSignalMaxCandidate = 2048
	rtcSignalMaxDetail    = 512
	rtcSignalMaxMid       = 64
	rtcSignalMaxUfrag     = 256

	rtcMaxPeers             = 16
	rtcMaxSessions          = 64
	rtcMaxRemoteCandidates  = 64
	rtcMaxPendingCandidates = 64
	rtcMaxLocalCandidates   = 64
	rtcGatherWait           = 2 * time.Second
	rtcPeerCommandBuffer    = 32
	rtcPeerEventBuffer      = 64
)

// rtcAPIFactory creates the Pion API for peers. Tests may replace it through Service.rtcNewAPI to avoid real
// PeerConnections in deterministic, high-volume property tests.
type rtcAPIFactory func() (*webrtc.API, error)

// defaultRTCAPI builds the shared Pion API. Loopback candidates are enabled so a viewer on the same computer
// negotiates over 127.0.0.1 as well as its LAN addresses; ICE media stays inside the node process and never
// weakens the guest Chromium's proxy policy.
func defaultRTCAPI() (*webrtc.API, error) {
	var se webrtc.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	return webrtc.NewAPI(webrtc.WithSettingEngine(se)), nil
}

// validateRTCSignal mirrors the hub's signaling contract validation (previeworigin/rtc_signal.go and
// spec/fixtures/preview-rtc/signaling.json): version 1, valid session/tab binding, positive epoch and generation,
// kind-specific shape, bounded strings and fail-closed unknown kinds.
func validateRTCSignal(sig nodeproto.PreviewRTCSignal) error {
	if sig.Version != nodeproto.PreviewRTCSignalVersion {
		return fmt.Errorf("unsupported signaling version %d", sig.Version)
	}
	if err := sig.Session.Validate(); err != nil {
		return err
	}
	if err := sig.Tab.Validate(); err != nil {
		return err
	}
	if sig.Epoch == 0 || sig.Generation == 0 {
		return errors.New("epoch and generation must be positive")
	}
	switch sig.Kind {
	case nodeproto.PreviewRTCSignalOffer, nodeproto.PreviewRTCSignalAnswer:
		if sig.Candidate != nil || sig.Degrade != nil {
			return fmt.Errorf("%s must not carry candidate or degrade", sig.Kind)
		}
		if strings.TrimSpace(sig.SDP) == "" {
			return fmt.Errorf("%s requires sdp", sig.Kind)
		}
		if len(sig.SDP) > rtcSignalMaxSDP {
			return errors.New("sdp is too large")
		}
	case nodeproto.PreviewRTCSignalCandidate:
		if sig.SDP != "" || sig.Degrade != nil {
			return errors.New("candidate must not carry sdp or degrade")
		}
		if sig.Candidate == nil {
			return errors.New("candidate requires candidate")
		}
		if err := validateRTCCandidate(*sig.Candidate); err != nil {
			return err
		}
	case nodeproto.PreviewRTCSignalDegrade:
		if sig.SDP != "" || sig.Candidate != nil || sig.Degrade == nil {
			return errors.New("degrade requires degrade and no sdp or candidate")
		}
		if !sig.Degrade.Reason.Valid() {
			return fmt.Errorf("unknown fallback reason %q", sig.Degrade.Reason)
		}
		if len(sig.Degrade.Detail) > rtcSignalMaxDetail {
			return errors.New("degrade detail is too large")
		}
	default:
		return fmt.Errorf("unknown signaling kind %q", sig.Kind)
	}
	return nil
}

func validateRTCCandidate(c nodeproto.PreviewRTCICECandidate) error {
	if strings.TrimSpace(c.Candidate) == "" {
		return errors.New("candidate requires a candidate string")
	}
	if len(c.Candidate) > rtcSignalMaxCandidate {
		return errors.New("candidate is too large")
	}
	if !printableRTCString(c.Candidate) || !printableRTCString(c.SDPMid) || !printableRTCString(c.UsernameFragment) {
		return errors.New("candidate contains a control character")
	}
	if len(c.SDPMid) > rtcSignalMaxMid || len(c.UsernameFragment) > rtcSignalMaxUfrag {
		return errors.New("candidate attributes are too large")
	}
	if c.SDPMLineIndex != nil && *c.SDPMLineIndex > 255 {
		return errors.New("candidate sdp_mline_index is out of range")
	}
	return nil
}

func printableRTCString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// rtcSignalPairFresher reports whether (epoch, generation) is strictly newer lexicographically.
func rtcSignalPairFresher(epoch, generation, lastEpoch, lastGeneration uint64) bool {
	if epoch == 0 || generation == 0 {
		return false
	}
	return epoch > lastEpoch || epoch == lastEpoch && generation > lastGeneration
}

// rtcFSMStep is one pure state-machine transition step.
type rtcFSMStep struct {
	From       nodeproto.PreviewRTCState
	To         nodeproto.PreviewRTCState
	Accepted   bool
	Changed    bool
	Reason     string
	Epoch      uint64
	Generation uint64
}

// rtcFSMSnapshot is an atomic read of the pure state machine.
type rtcFSMSnapshot struct {
	State      nodeproto.PreviewRTCState
	Reason     string
	Epoch      uint64
	Generation uint64
}

// rtcFSM is the node-side pure transport/fallback state machine matching the hub's reference model and
// spec/fixtures/preview-rtc/fsm-cases.json: idle/connecting -> webrtc -> degraded_cdp/closed, bounded connect
// timeout, monotonic degradation, stale (epoch, generation) rejection and idempotent close. It has no locks,
// timers or goroutines; the peer actor calls it sequentially and injects time.
type rtcFSM struct {
	state      nodeproto.PreviewRTCState
	reason     string
	epoch      uint64
	generation uint64
	timeout    time.Duration
	deadline   time.Time
	now        time.Time
	hasTime    bool
}

func newRTCFSM(capable bool, timeout time.Duration) *rtcFSM {
	if timeout <= 0 {
		timeout = screenport.PreviewRTCConnectTimeout
	}
	f := &rtcFSM{state: nodeproto.PreviewRTCStateIdle, timeout: timeout}
	if !capable {
		f.state = nodeproto.PreviewRTCStateDegradedCDP
		f.reason = string(nodeproto.PreviewRTCFallbackCapabilityAbsent)
	}
	return f
}

func (f *rtcFSM) offer(at time.Time, epoch, generation uint64) rtcFSMStep {
	return f.signal(at, epoch, generation, nodeproto.PreviewRTCSignalOffer, "")
}

func (f *rtcFSM) answer(at time.Time, epoch, generation uint64) rtcFSMStep {
	return f.signal(at, epoch, generation, nodeproto.PreviewRTCSignalAnswer, "")
}

func (f *rtcFSM) candidate(at time.Time, epoch, generation uint64) rtcFSMStep {
	return f.signal(at, epoch, generation, nodeproto.PreviewRTCSignalCandidate, "")
}

func (f *rtcFSM) connected(at time.Time, epoch, generation uint64) rtcFSMStep {
	return f.signal(at, epoch, generation, "connected", "")
}

func (f *rtcFSM) degrade(at time.Time, epoch, generation uint64, reason string) rtcFSMStep {
	return f.signal(at, epoch, generation, nodeproto.PreviewRTCSignalDegrade, reason)
}

func (f *rtcFSM) tick(at time.Time) rtcFSMStep {
	from := f.state
	f.advance(at)
	return rtcFSMStep{From: from, To: f.state, Accepted: true, Changed: from != f.state, Reason: f.reason, Epoch: f.epoch, Generation: f.generation}
}

func (f *rtcFSM) close() rtcFSMStep {
	from := f.state
	if f.state != nodeproto.PreviewRTCStateClosed {
		f.state = nodeproto.PreviewRTCStateClosed
		f.reason = string(nodeproto.PreviewRTCStateClosed)
		f.deadline = time.Time{}
	}
	return rtcFSMStep{From: from, To: f.state, Accepted: true, Changed: from != f.state, Reason: f.reason, Epoch: f.epoch, Generation: f.generation}
}

// connectedNow records a peer connection becoming established without consuming a client signaling counter.
func (f *rtcFSM) connectedNow(at time.Time) rtcFSMStep {
	from := f.state
	f.advance(at)
	if f.state == nodeproto.PreviewRTCStateIdle || f.state == nodeproto.PreviewRTCStateConnecting {
		f.state = nodeproto.PreviewRTCStateWebRTC
		f.reason = ""
		f.deadline = time.Time{}
	}
	return rtcFSMStep{From: from, To: f.state, Accepted: true, Changed: from != f.state, Reason: f.reason, Epoch: f.epoch, Generation: f.generation}
}

// fail records an internal transport failure or DataChannel degrade without consuming a client signaling counter.
// Once degraded_cdp the first reason is kept and state never moves back.
func (f *rtcFSM) fail(at time.Time, reason string) rtcFSMStep {
	from := f.state
	f.advance(at)
	if f.state != nodeproto.PreviewRTCStateClosed && f.state != nodeproto.PreviewRTCStateDegradedCDP {
		if !nodeproto.PreviewRTCDegradeReason(reason).Valid() {
			reason = string(nodeproto.PreviewRTCFallbackError)
		}
		f.state = nodeproto.PreviewRTCStateDegradedCDP
		f.reason = reason
		f.deadline = time.Time{}
	}
	return rtcFSMStep{From: from, To: f.state, Accepted: true, Changed: from != f.state, Reason: f.reason, Epoch: f.epoch, Generation: f.generation}
}

func (f *rtcFSM) snapshot() rtcFSMSnapshot {
	return rtcFSMSnapshot{State: f.state, Reason: f.reason, Epoch: f.epoch, Generation: f.generation}
}

func (f *rtcFSM) connectDeadline() (time.Time, bool) {
	if f.state != nodeproto.PreviewRTCStateConnecting || f.hasTime == false {
		return time.Time{}, false
	}
	return f.deadline, true
}

func (f *rtcFSM) signal(at time.Time, epoch, generation uint64, kind nodeproto.PreviewRTCSignalKind, reason string) rtcFSMStep {
	from := f.state
	f.advance(at)
	accepted := false
	if f.state != nodeproto.PreviewRTCStateClosed && rtcSignalPairFresher(epoch, generation, f.epoch, f.generation) {
		accepted = true
		f.epoch, f.generation = epoch, generation
		switch kind {
		case nodeproto.PreviewRTCSignalOffer, nodeproto.PreviewRTCSignalAnswer:
			if f.state == nodeproto.PreviewRTCStateIdle {
				f.state = nodeproto.PreviewRTCStateConnecting
				f.reason = ""
				f.deadline = f.now.Add(f.timeout)
			}
		case nodeproto.PreviewRTCSignalCandidate:
		case "connected":
			if f.state == nodeproto.PreviewRTCStateIdle || f.state == nodeproto.PreviewRTCStateConnecting {
				f.state = nodeproto.PreviewRTCStateWebRTC
				f.reason = ""
				f.deadline = time.Time{}
			}
		case nodeproto.PreviewRTCSignalDegrade:
			if f.state != nodeproto.PreviewRTCStateDegradedCDP {
				r := reason
				if !nodeproto.PreviewRTCDegradeReason(r).Valid() {
					r = string(nodeproto.PreviewRTCFallbackError)
				}
				f.state = nodeproto.PreviewRTCStateDegradedCDP
				f.reason = r
				f.deadline = time.Time{}
			}
		}
	}
	return rtcFSMStep{From: from, To: f.state, Accepted: accepted, Changed: from != f.state, Reason: f.reason, Epoch: f.epoch, Generation: f.generation}
}

func (f *rtcFSM) advance(at time.Time) {
	if !f.hasTime {
		f.now = at
		f.hasTime = true
	} else if at.After(f.now) {
		f.now = at
	}
	if f.state == nodeproto.PreviewRTCStateConnecting && !f.now.Before(f.deadline) {
		f.state = nodeproto.PreviewRTCStateDegradedCDP
		f.reason = string(nodeproto.PreviewRTCFallbackICETimeout)
		f.deadline = time.Time{}
	}
}

type rtcPeerKey struct {
	session nodeproto.PreviewSessionID
	tab     nodeproto.PreviewTabID
}

type rtcSessionCounters struct {
	epoch      uint64
	generation uint64
	seq        uint64
}

type rtcPeerSnapshot struct {
	State      nodeproto.PreviewRTCState
	Reason     string
	Epoch      uint64
	Generation uint64
}

const rtcCommandSignal = iota

type rtcCommand struct {
	kind  uint8
	ctx   context.Context
	sig   nodeproto.PreviewRTCSignal
	reply chan rtcReply
}

type rtcReply struct {
	result nodeproto.PreviewRTCSignalResult
	err    error
}

const (
	rtcEventConnected = iota
	rtcEventFailed
	rtcEventClosed
	rtcEventDataChannelDegrade
	rtcEventDataChannelFail
	rtcEventVideoFailed
)

type rtcPeerEvent struct {
	kind   uint8
	reason string
}

// rtcManager owns every peer of one node Service. Its mutex guards only maps and counters, never Pion or network
// calls; EndAll snapshots and clears under the lock and closes each peer after unlocking.
type rtcManager struct {
	svc *Service

	mu         sync.Mutex
	peers      map[rtcPeerKey]*rtcPeer
	sessions   map[nodeproto.PreviewSessionID]rtcSessionCounters
	sessionSeq uint64
	teardown   uint64

	// admitMu fences signaling admission against module disable/EndAll. Signal holds RLock only through peer
	// registration (never across Pion IO); SetPreviewRTCActive(false) waits for in-flight admissions to finish and
	// rejects new ones, and EndAll marks the teardown window so no peer is admitted after the final sweep.
	admitMu  sync.RWMutex
	disabled bool
	ending   int

	apiMu   sync.Mutex
	api     *webrtc.API
	apiErr  error
	apiInit bool
}

func newRTCManager(svc *Service) *rtcManager {
	return &rtcManager{
		svc:      svc,
		peers:    map[rtcPeerKey]*rtcPeer{},
		sessions: map[nodeproto.PreviewSessionID]rtcSessionCounters{},
	}
}

func (m *rtcManager) bridge() screenport.PreviewInputBridge { return m.svc.bridge }

func (m *rtcManager) videoBridge() screenport.PreviewVideoFrameBridge { return m.svc.videoBridge }

func (m *rtcManager) timeout() time.Duration {
	if m.svc.rtcTimeout > 0 {
		return m.svc.rtcTimeout
	}
	return screenport.PreviewRTCConnectTimeout
}

func (m *rtcManager) peerAPI() (*webrtc.API, error) {
	if m.svc.rtcNewAPI != nil {
		return m.svc.rtcNewAPI()
	}
	m.apiMu.Lock()
	defer m.apiMu.Unlock()
	if !m.apiInit {
		m.api, m.apiErr = defaultRTCAPI()
		m.apiInit = true
	}
	return m.api, m.apiErr
}

// removePeer drops one closed peer from the active map. Per-session (epoch, generation) counters stay as bounded
// tombstones so a stale signal cannot be replayed after a tab or peer closes; rtcMaxSessions bounds how many
// sessions are retained and only sessions without an active peer can be evicted.
func (m *rtcManager) removePeer(p *rtcPeer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur := m.peers[p.key]; cur == p {
		delete(m.peers, p.key)
	}
}

func (m *rtcManager) peerCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.peers)
}

func (m *rtcManager) sessionCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

func (m *rtcManager) sessionHasPeerLocked(session nodeproto.PreviewSessionID) bool {
	for key := range m.peers {
		if key.session == session {
			return true
		}
	}
	return false
}

// storeSessionLocked updates one session's ordering counters and refreshes its recency. A new session first
// evicts the least recently touched tombstone without an active peer when the session bound is reached. The
// caller holds m.mu.
func (m *rtcManager) storeSessionLocked(sig nodeproto.PreviewRTCSignal) bool {
	if _, ok := m.sessions[sig.Session]; !ok && len(m.sessions) >= rtcMaxSessions {
		var victim nodeproto.PreviewSessionID
		oldest := uint64(0)
		for session, counters := range m.sessions {
			if m.sessionHasPeerLocked(session) {
				continue
			}
			if victim == "" || counters.seq < oldest {
				victim, oldest = session, counters.seq
			}
		}
		if victim == "" {
			return false
		}
		delete(m.sessions, victim)
	}
	m.sessionSeq++
	m.sessions[sig.Session] = rtcSessionCounters{epoch: sig.Epoch, generation: sig.Generation, seq: m.sessionSeq}
	return true
}

// Signal validates, order-checks and dispatches one signaling envelope. An inactive tab is rejected before any
// session ordering state is allocated; only active preview sessions create or advance counters. Admission holds
// admitMu.RLock only through peer registration and releases it before any blocking Pion work.
func (m *rtcManager) Signal(ctx context.Context, sig nodeproto.PreviewRTCSignal) (nodeproto.PreviewRTCSignalResult, error) {
	if err := validateRTCSignal(sig); err != nil {
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "invalid_argument", Message: err.Error()}
	}
	bridge := m.bridge()
	if bridge == nil {
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "unavailable", Message: "preview input bridge is unavailable"}
	}
	key := rtcPeerKey{session: sig.Session, tab: sig.Tab}
	m.admitMu.RLock()
	if m.disabled || m.ending > 0 {
		m.admitMu.RUnlock()
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "unavailable", Message: "preview WebRTC signaling is disabled"}
	}
	admitted := true
	releaseAdmission := func() {
		if admitted {
			admitted = false
			m.admitMu.RUnlock()
		}
	}
	defer releaseAdmission()
	m.mu.Lock()
	last := m.sessions[sig.Session]
	fresh := rtcSignalPairFresher(sig.Epoch, sig.Generation, last.epoch, last.generation)
	existing := m.peers[key]
	teardown := m.teardown
	if !fresh {
		snap := rtcPeerSnapshot{State: nodeproto.PreviewRTCStateIdle}
		if existing != nil {
			snap = existing.snapshot()
		}
		m.mu.Unlock()
		return rtcSignalResult(false, snap, last.epoch, last.generation, "", nil), nil
	}
	if existing != nil {
		m.sessionSeq++
		last.epoch, last.generation, last.seq = sig.Epoch, sig.Generation, m.sessionSeq
		m.sessions[sig.Session] = last
		m.mu.Unlock()
		releaseAdmission()
		return existing.signal(ctx, sig)
	}
	if len(m.peers) >= rtcMaxPeers {
		m.mu.Unlock()
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "resource_exhausted", Message: "too many preview WebRTC peers"}
	}
	m.mu.Unlock()
	if !bridge.HasPreviewTab(sig.Session, sig.Tab) {
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "not_found", Message: "preview tab is not active"}
	}
	p := newRTCPeer(m, key)
	release, err := bridge.BindPreviewRTCPeer(sig.Session, sig.Tab, p.Close)
	if err != nil {
		p.Close()
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "not_found", Message: "preview tab is not active"}
	}
	p.setRelease(release)
	m.mu.Lock()
	if m.teardown != teardown {
		m.mu.Unlock()
		p.Close()
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "unavailable", Message: "preview WebRTC teardown in progress"}
	}
	last = m.sessions[sig.Session]
	if !rtcSignalPairFresher(sig.Epoch, sig.Generation, last.epoch, last.generation) {
		snap := rtcPeerSnapshot{State: nodeproto.PreviewRTCStateIdle}
		if cur := m.peers[key]; cur != nil {
			snap = cur.snapshot()
		}
		m.mu.Unlock()
		p.Close()
		return rtcSignalResult(false, snap, last.epoch, last.generation, "", nil), nil
	}
	if cur := m.peers[key]; cur != nil {
		if !m.storeSessionLocked(sig) {
			m.mu.Unlock()
			p.Close()
			return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "resource_exhausted", Message: "too many preview WebRTC sessions"}
		}
		m.mu.Unlock()
		p.Close()
		releaseAdmission()
		return cur.signal(ctx, sig)
	}
	if len(m.peers) >= rtcMaxPeers {
		m.mu.Unlock()
		p.Close()
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "resource_exhausted", Message: "too many preview WebRTC peers"}
	}
	if p.isClosed() {
		m.mu.Unlock()
		p.Close()
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "not_found", Message: "preview tab is not active"}
	}
	if !m.storeSessionLocked(sig) {
		m.mu.Unlock()
		p.Close()
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "resource_exhausted", Message: "too many preview WebRTC sessions"}
	}
	m.peers[key] = p
	m.mu.Unlock()
	p.start()
	releaseAdmission()
	return p.signal(ctx, sig)
}

// SetPreviewRTCActive updates whether new signaling may be admitted. Disabling waits for in-progress admissions to
// finish registration; enabling reopens admission for a fresh module turn.
func (m *rtcManager) SetPreviewRTCActive(active bool) {
	m.admitMu.Lock()
	m.disabled = !active
	m.admitMu.Unlock()
}

// ClosePreviewRTC closes one peer bound to session and tab. Idempotent.
func (m *rtcManager) ClosePreviewRTC(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID) {
	m.mu.Lock()
	p := m.peers[rtcPeerKey{session: session, tab: tab}]
	m.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// EndAll tears down every peer and clears session ordering state. Idempotent. Admission is closed for the teardown
// window so no peer can be registered after the sweep; a module disable keeps admission closed until re-enabled.
func (m *rtcManager) EndAll() {
	m.admitMu.Lock()
	m.ending++
	m.admitMu.Unlock()
	defer func() {
		m.admitMu.Lock()
		m.ending--
		m.admitMu.Unlock()
	}()

	m.mu.Lock()
	m.teardown++
	peers := make([]*rtcPeer, 0, len(m.peers))
	for key, p := range m.peers {
		delete(m.peers, key)
		peers = append(peers, p)
	}
	m.sessions = map[nodeproto.PreviewSessionID]rtcSessionCounters{}
	m.sessionSeq = 0
	m.mu.Unlock()
	for _, p := range peers {
		p.Close()
	}
	for _, p := range peers {
		<-p.done
	}
}

func rtcSignalResult(accepted bool, snap rtcPeerSnapshot, epoch, generation uint64, answer string, candidates []nodeproto.PreviewRTCICECandidate) nodeproto.PreviewRTCSignalResult {
	transport := nodeproto.PreviewRTCTransportCDP
	var fallback nodeproto.PreviewRTCFallbackReason
	switch snap.State {
	case nodeproto.PreviewRTCStateConnecting, nodeproto.PreviewRTCStateWebRTC:
		transport = nodeproto.PreviewRTCTransportWebRTC
	case nodeproto.PreviewRTCStateDegradedCDP:
		fallback = nodeproto.PreviewRTCFallbackReason(snap.Reason)
		if fallback == "" {
			fallback = nodeproto.PreviewRTCFallbackError
		}
	}
	return nodeproto.PreviewRTCSignalResult{
		OK:         true,
		Accepted:   accepted,
		State:      snap.State,
		Transport:  transport,
		Fallback:   fallback,
		Epoch:      epoch,
		Generation: generation,
		AnswerSDP:  answer,
		Candidates: candidates,
	}
}

// rtcPeer is the per-(session, tab) peer actor.
type rtcPeer struct {
	mgr *rtcManager
	key rtcPeerKey

	cmds   chan rtcCommand
	events chan rtcPeerEvent
	stop   chan struct{}
	done   chan struct{}

	doneOnce  sync.Once
	closeOnce sync.Once

	mu            sync.Mutex
	closed        bool
	started       bool
	pc            *webrtc.PeerConnection
	dcs           map[string]*webrtc.DataChannel
	video         *rtcVideoTrack
	videoRelease  func()
	release       func()
	localCands    []nodeproto.PreviewRTCICECandidate
	pendingCands  []nodeproto.PreviewRTCICECandidate
	remoteCandCnt int
	snap          rtcPeerSnapshot
	gatherDone    chan struct{}
	gatherOnce    sync.Once

	// Actor-owned state, never touched outside run/handleSignal.
	fsm      *rtcFSM
	timer    *time.Timer
	timerC   <-chan time.Time
	pcClosed bool
	videoPC  *webrtc.PeerConnection
}

func newRTCPeer(mgr *rtcManager, key rtcPeerKey) *rtcPeer {
	return &rtcPeer{
		mgr:        mgr,
		key:        key,
		cmds:       make(chan rtcCommand, rtcPeerCommandBuffer),
		events:     make(chan rtcPeerEvent, rtcPeerEventBuffer),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
		dcs:        map[string]*webrtc.DataChannel{},
		snap:       rtcPeerSnapshot{State: nodeproto.PreviewRTCStateIdle},
		gatherDone: make(chan struct{}),
	}
}

func (p *rtcPeer) markDone() { p.doneOnce.Do(func() { close(p.done) }) }

func (p *rtcPeer) setRelease(release func()) {
	p.mu.Lock()
	if p.closed && release != nil {
		p.mu.Unlock()
		release()
		return
	}
	p.release = release
	p.mu.Unlock()
}

func (p *rtcPeer) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *rtcPeer) snapshot() rtcPeerSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snap
}

func (p *rtcPeer) publish(fsm rtcFSMSnapshot) {
	p.mu.Lock()
	p.snap = rtcPeerSnapshot{State: fsm.State, Reason: fsm.Reason, Epoch: fsm.Epoch, Generation: fsm.Generation}
	p.mu.Unlock()
}

// Close marks the peer closed, closes its Pion resources, releases its tab binding and removes it from the
// manager. It never waits for an in-flight command, so callers such as EndAll and tab close cannot deadlock.
func (p *rtcPeer) Close() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		wasStarted := p.started
		p.closed = true
		pc := p.pc
		p.pc = nil
		dcs := p.dcs
		p.dcs = map[string]*webrtc.DataChannel{}
		video := p.video
		p.video = nil
		videoRelease := p.videoRelease
		p.videoRelease = nil
		release := p.release
		p.release = nil
		p.mu.Unlock()
		close(p.stop)
		for _, dc := range dcs {
			if dc != nil {
				_ = dc.Close()
			}
		}
		if pc != nil {
			_ = pc.Close()
		}
		if video != nil {
			_ = video.Close()
		}
		if release != nil {
			release()
		}
		if videoRelease != nil {
			videoRelease()
		}
		p.mgr.removePeer(p)
		if !wasStarted {
			p.markDone()
		}
	})
}

func (p *rtcPeer) start() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		p.markDone()
		return
	}
	p.started = true
	p.mu.Unlock()
	go p.run()
}

func (p *rtcPeer) signal(ctx context.Context, sig nodeproto.PreviewRTCSignal) (nodeproto.PreviewRTCSignalResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reply := make(chan rtcReply, 1)
	select {
	case p.cmds <- rtcCommand{kind: rtcCommandSignal, ctx: ctx, sig: sig, reply: reply}:
	case <-ctx.Done():
		return nodeproto.PreviewRTCSignalResult{}, ctx.Err()
	case <-p.stop:
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}
	}
	select {
	case r := <-reply:
		return r.result, r.err
	case <-ctx.Done():
		return nodeproto.PreviewRTCSignalResult{}, ctx.Err()
	case <-p.stop:
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}
	}
}

func (p *rtcPeer) postEvent(ev rtcPeerEvent) {
	select {
	case p.events <- ev:
	case <-p.stop:
	default:
	}
}

func (p *rtcPeer) armTimer(d time.Duration) {
	p.disarmTimer()
	if d <= 0 {
		d = screenport.PreviewRTCConnectTimeout
	}
	p.timer = time.NewTimer(d)
	p.timerC = p.timer.C
}

func (p *rtcPeer) disarmTimer() {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.timerC = nil
}

func (p *rtcPeer) run() {
	defer p.markDone()
	defer p.disarmTimer()
	p.fsm = newRTCFSM(true, p.mgr.timeout())
	p.publish(p.fsm.snapshot())
	for {
		select {
		case <-p.stop:
			return
		case <-p.timerC:
			p.timerC = nil
			if p.timer != nil {
				p.timer = nil
			}
			now := time.Now()
			step := p.fsm.tick(now)
			p.publish(p.fsm.snapshot())
			if step.To == nodeproto.PreviewRTCStateDegradedCDP {
				p.closePC()
			}
		case ev := <-p.events:
			p.handleEvent(ev)
		case cmd := <-p.cmds:
			if cmd.ctx != nil {
				select {
				case <-cmd.ctx.Done():
					cmd.reply <- rtcReply{err: cmd.ctx.Err()}
					continue
				default:
				}
			}
			cmd.reply <- p.handleSignal(cmd)
		}
	}
}

func (p *rtcPeer) handleEvent(ev rtcPeerEvent) {
	if p.fsm == nil {
		return
	}
	now := time.Now()
	switch ev.kind {
	case rtcEventConnected:
		step := p.fsm.connectedNow(now)
		if step.To == nodeproto.PreviewRTCStateWebRTC {
			p.disarmTimer()
		}
		p.publish(p.fsm.snapshot())
	case rtcEventFailed, rtcEventClosed:
		step := p.fsm.fail(now, string(nodeproto.PreviewRTCFallbackError))
		if step.To == nodeproto.PreviewRTCStateDegradedCDP {
			p.disarmTimer()
			p.closePC()
		}
		p.publish(p.fsm.snapshot())
	case rtcEventDataChannelDegrade:
		step := p.fsm.fail(now, ev.reason)
		if step.To == nodeproto.PreviewRTCStateDegradedCDP {
			p.disarmTimer()
			p.closePC()
		}
		p.publish(p.fsm.snapshot())
	case rtcEventDataChannelFail:
		step := p.fsm.fail(now, string(nodeproto.PreviewRTCFallbackError))
		if step.To == nodeproto.PreviewRTCStateDegradedCDP {
			p.disarmTimer()
			p.closePC()
		}
		p.publish(p.fsm.snapshot())
	case rtcEventVideoFailed:
		step := p.fsm.fail(now, string(nodeproto.PreviewRTCFallbackError))
		if step.To == nodeproto.PreviewRTCStateDegradedCDP {
			p.disarmTimer()
			p.closePC()
		}
		p.publish(p.fsm.snapshot())
	}
}

func (p *rtcPeer) handleSignal(cmd rtcCommand) rtcReply {
	if p.fsm == nil {
		return rtcReply{err: &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}}
	}
	sig := cmd.sig
	now := time.Now()
	before := p.fsm.snapshot()
	if before.State == nodeproto.PreviewRTCStateClosed || p.isClosed() {
		return rtcReply{err: &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}}
	}
	if sig.Kind == nodeproto.PreviewRTCSignalOffer &&
		before.State != nodeproto.PreviewRTCStateDegradedCDP &&
		rtcSignalPairFresher(sig.Epoch, sig.Generation, before.Epoch, before.Generation) &&
		rtcOfferAcceptsVideo(sig.SDP) {
		if err := p.startVideo(cmd.ctx); err != nil {
			reason := nodeproto.PreviewRTCFallbackError
			if errors.Is(err, errRTCVideoUnsupported) {
				reason = nodeproto.PreviewRTCFallbackUnsupported
			}
			step := p.fsm.offer(now, sig.Epoch, sig.Generation)
			p.fsm.fail(time.Now(), string(reason))
			p.publish(p.fsm.snapshot())
			snap := p.snapshot()
			return rtcReply{result: rtcSignalResult(step.Accepted, snap, snap.Epoch, snap.Generation, "", nil)}
		}
		now = time.Now()
	}
	var step rtcFSMStep
	switch sig.Kind {
	case nodeproto.PreviewRTCSignalOffer:
		step = p.fsm.offer(now, sig.Epoch, sig.Generation)
	case nodeproto.PreviewRTCSignalAnswer:
		step = p.fsm.answer(now, sig.Epoch, sig.Generation)
	case nodeproto.PreviewRTCSignalCandidate:
		step = p.fsm.candidate(now, sig.Epoch, sig.Generation)
	case nodeproto.PreviewRTCSignalDegrade:
		reason := nodeproto.PreviewRTCFallbackError
		if sig.Degrade != nil {
			reason = sig.Degrade.Reason.FallbackReason()
		}
		step = p.fsm.degrade(now, sig.Epoch, sig.Generation, string(reason))
	default:
		return rtcReply{err: &rpc.Error{Code: "invalid_argument", Message: "unknown signaling kind"}}
	}
	p.publish(p.fsm.snapshot())
	if step.To == nodeproto.PreviewRTCStateDegradedCDP && before.State != nodeproto.PreviewRTCStateDegradedCDP {
		p.disarmTimer()
		p.closePC()
	}
	if step.To == nodeproto.PreviewRTCStateWebRTC {
		p.disarmTimer()
	}
	if step.To == nodeproto.PreviewRTCStateConnecting && before.State == nodeproto.PreviewRTCStateIdle {
		p.armTimer(p.mgr.timeout())
	}
	if !step.Accepted {
		return rtcReply{result: rtcSignalResult(false, p.snapshot(), step.Epoch, step.Generation, "", nil)}
	}
	if step.To == nodeproto.PreviewRTCStateDegradedCDP {
		return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, "", nil)}
	}
	switch sig.Kind {
	case nodeproto.PreviewRTCSignalOffer:
		answer, candidates, err := p.applyOffer(cmd.ctx, sig, step.Epoch, step.Generation)
		if err != nil {
			p.degradeFromError(now, step.Epoch, step.Generation)
			return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, "", nil), err: err}
		}
		return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, answer, candidates)}
	case nodeproto.PreviewRTCSignalAnswer:
		if err := p.applyAnswer(sig); err != nil {
			p.degradeFromError(now, step.Epoch, step.Generation)
			return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, "", nil), err: err}
		}
		return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, "", nil)}
	case nodeproto.PreviewRTCSignalCandidate:
		if err := p.addRemoteCandidate(sig.Candidate); err != nil {
			p.degradeFromError(now, step.Epoch, step.Generation)
			return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, "", nil), err: err}
		}
		return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, "", nil)}
	}
	return rtcReply{result: rtcSignalResult(true, p.snapshot(), step.Epoch, step.Generation, "", nil)}
}

func (p *rtcPeer) degradeFromError(at time.Time, epoch, generation uint64) {
	p.fsm.fail(at, string(nodeproto.PreviewRTCFallbackError))
	p.disarmTimer()
	p.closePC()
	p.publish(p.fsm.snapshot())
}

func (p *rtcPeer) currentVideo() *rtcVideoTrack {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.video
}

// startVideo probes and starts the peer's preview video track and binds it to the active preview tab's frame
// source. It is called from the peer actor before an offer is answered. Missing encoders or frame support return
// errRTCVideoUnsupported so the peer degrades one-way to CDP; any other failure degrades with the error reason.
func (p *rtcPeer) startVideo(ctx context.Context) error {
	if p.isClosed() {
		return &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}
	}
	if p.currentVideo() != nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	bridge := p.mgr.videoBridge()
	if bridge == nil {
		return errRTCVideoUnsupported
	}
	cfg := defaultRTCVideoConfig()
	selection := p.mgr.svc.selectVideoEncoder(ctx, cfg)
	if selection.Kind == rtcVideoEncoderCDP || selection.Start == nil {
		return errRTCVideoUnsupported
	}
	encoder, err := selection.Start(ctx)
	if err != nil {
		return err
	}
	track, err := newRTCVideoTrack(cfg, encoder, nil, func(error) {
		p.postEvent(rtcPeerEvent{kind: rtcEventVideoFailed, reason: string(nodeproto.PreviewRTCFallbackError)})
	})
	if err != nil {
		_ = encoder.Close()
		return err
	}
	release, err := bridge.BindPreviewVideoFrameSink(p.key.session, p.key.tab, func(frame screenport.PreviewVideoFrame) {
		track.DeliverPreviewVideoFrame(frame)
	})
	if err != nil {
		_ = track.Close()
		return err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = track.Close()
		release()
		return &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}
	}
	p.video = track
	p.videoRelease = release
	p.mu.Unlock()
	return nil
}

func (p *rtcPeer) closePC() {
	p.videoPC = nil
	p.mu.Lock()
	pc := p.pc
	p.pc = nil
	dcs := p.dcs
	p.dcs = map[string]*webrtc.DataChannel{}
	video := p.video
	p.video = nil
	videoRelease := p.videoRelease
	p.videoRelease = nil
	p.mu.Unlock()
	for _, dc := range dcs {
		if dc != nil {
			_ = dc.Close()
		}
	}
	if pc != nil {
		_ = pc.Close()
	}
	if video != nil {
		_ = video.Close()
	}
	if videoRelease != nil {
		videoRelease()
	}
}

func (p *rtcPeer) ensurePC() (*webrtc.PeerConnection, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}
	}
	if p.pc != nil {
		pc := p.pc
		p.mu.Unlock()
		return pc, nil
	}
	p.mu.Unlock()
	api, err := p.mgr.peerAPI()
	if err != nil {
		return nil, &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is unavailable"}
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, &rpc.Error{Code: "browser_failed", Message: "could not create preview WebRTC peer"}
	}
	pc.OnICECandidate(func(c *webrtc.ICECandidate) { p.onLocalCandidate(c) })
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) { p.onPCState(s) })
	pc.OnDataChannel(func(dc *webrtc.DataChannel) { p.onDataChannel(dc) })
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = pc.Close()
		return nil, &rpc.Error{Code: "unavailable", Message: "preview WebRTC peer is closed"}
	}
	if p.pc != nil {
		existing := p.pc
		p.mu.Unlock()
		_ = pc.Close()
		return existing, nil
	}
	p.pc = pc
	p.mu.Unlock()
	return pc, nil
}

func (p *rtcPeer) applyOffer(ctx context.Context, sig nodeproto.PreviewRTCSignal, epoch, generation uint64) (string, []nodeproto.PreviewRTCICECandidate, error) {
	pc, err := p.ensurePC()
	if err != nil {
		return "", nil, err
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sig.SDP}); err != nil {
		return "", nil, &rpc.Error{Code: "invalid_argument", Message: "could not apply preview WebRTC offer"}
	}
	if err := p.flushPendingCandidates(pc); err != nil {
		return "", nil, err
	}
	if video := p.currentVideo(); video != nil && p.videoPC != pc {
		if _, err := pc.AddTrack(video.localTrack()); err != nil {
			return "", nil, &rpc.Error{Code: "browser_failed", Message: "could not add preview WebRTC video track"}
		}
		p.videoPC = pc
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return "", nil, &rpc.Error{Code: "invalid_argument", Message: "could not create preview WebRTC answer"}
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		return "", nil, &rpc.Error{Code: "invalid_argument", Message: "could not apply preview WebRTC answer"}
	}
	p.waitGather(ctx)
	p.mu.Lock()
	candidates := append([]nodeproto.PreviewRTCICECandidate(nil), p.localCands...)
	p.mu.Unlock()
	return answer.SDP, candidates, nil
}

func (p *rtcPeer) waitGather(ctx context.Context) {
	timer := time.NewTimer(rtcGatherWait)
	defer timer.Stop()
	select {
	case <-p.gatherDone:
	case <-timer.C:
	case <-p.stop:
	case <-ctx.Done():
	}
}

func (p *rtcPeer) applyAnswer(sig nodeproto.PreviewRTCSignal) error {
	p.mu.Lock()
	pc := p.pc
	p.mu.Unlock()
	if pc == nil || pc.SignalingState() != webrtc.SignalingStateHaveLocalOffer {
		return nil
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sig.SDP}); err != nil {
		return &rpc.Error{Code: "invalid_argument", Message: "could not apply preview WebRTC answer"}
	}
	return p.flushPendingCandidates(pc)
}

func (p *rtcPeer) addRemoteCandidate(c *nodeproto.PreviewRTCICECandidate) error {
	if c == nil {
		return &rpc.Error{Code: "invalid_argument", Message: "candidate requires candidate"}
	}
	init := candidateInit(*c)
	p.mu.Lock()
	p.remoteCandCnt++
	if p.remoteCandCnt > rtcMaxRemoteCandidates {
		p.mu.Unlock()
		return &rpc.Error{Code: "resource_exhausted", Message: "too many preview WebRTC candidates"}
	}
	pc := p.pc
	remoteSet := pc != nil && pc.RemoteDescription() != nil
	if !remoteSet {
		if len(p.pendingCands) >= rtcMaxPendingCandidates {
			p.mu.Unlock()
			return &rpc.Error{Code: "resource_exhausted", Message: "too many pending preview WebRTC candidates"}
		}
		p.pendingCands = append(p.pendingCands, *c)
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	if err := pc.AddICECandidate(init); err != nil {
		return &rpc.Error{Code: "invalid_argument", Message: "could not apply preview WebRTC candidate"}
	}
	return nil
}

func (p *rtcPeer) flushPendingCandidates(pc *webrtc.PeerConnection) error {
	p.mu.Lock()
	pending := append([]nodeproto.PreviewRTCICECandidate(nil), p.pendingCands...)
	p.pendingCands = nil
	p.mu.Unlock()
	for _, c := range pending {
		if err := pc.AddICECandidate(candidateInit(c)); err != nil {
			return &rpc.Error{Code: "invalid_argument", Message: "could not apply preview WebRTC candidate"}
		}
	}
	return nil
}

func candidateInit(c nodeproto.PreviewRTCICECandidate) webrtc.ICECandidateInit {
	init := webrtc.ICECandidateInit{Candidate: c.Candidate}
	if c.SDPMid != "" {
		mid := c.SDPMid
		init.SDPMid = &mid
	}
	if c.SDPMLineIndex != nil {
		idx := *c.SDPMLineIndex
		init.SDPMLineIndex = &idx
	}
	if c.UsernameFragment != "" {
		ufrag := c.UsernameFragment
		init.UsernameFragment = &ufrag
	}
	return init
}

func (p *rtcPeer) onLocalCandidate(c *webrtc.ICECandidate) {
	if c == nil {
		p.gatherOnce.Do(func() { close(p.gatherDone) })
		return
	}
	init := c.ToJSON()
	cand := nodeproto.PreviewRTCICECandidate{Candidate: init.Candidate}
	if init.SDPMid != nil {
		cand.SDPMid = *init.SDPMid
	}
	if init.SDPMLineIndex != nil {
		idx := *init.SDPMLineIndex
		cand.SDPMLineIndex = &idx
	}
	if init.UsernameFragment != nil {
		cand.UsernameFragment = *init.UsernameFragment
	}
	p.mu.Lock()
	if len(p.localCands) < rtcMaxLocalCandidates {
		p.localCands = append(p.localCands, cand)
	}
	p.mu.Unlock()
}

func (p *rtcPeer) onPCState(s webrtc.PeerConnectionState) {
	switch s {
	case webrtc.PeerConnectionStateConnected:
		p.postEvent(rtcPeerEvent{kind: rtcEventConnected})
	case webrtc.PeerConnectionStateFailed:
		p.postEvent(rtcPeerEvent{kind: rtcEventFailed})
	case webrtc.PeerConnectionStateClosed:
		p.postEvent(rtcPeerEvent{kind: rtcEventClosed})
	}
}

func (p *rtcPeer) onDataChannel(dc *webrtc.DataChannel) {
	if dc == nil {
		return
	}
	label := dc.Label()
	if label != rtcDataChannelInput && label != rtcDataChannelControl {
		_ = dc.Close()
		return
	}
	dc.OnMessage(func(msg webrtc.DataChannelMessage) { p.onDataMessage(label, dc, msg) })
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = dc.Close()
		return
	}
	if p.dcs == nil {
		p.dcs = map[string]*webrtc.DataChannel{}
	}
	p.dcs[label] = dc
	p.mu.Unlock()
}

func (p *rtcPeer) onDataMessage(label string, dc *webrtc.DataChannel, msg webrtc.DataChannelMessage) {
	ev, err := decodeRTCDataChannelMessage(label, msg.IsString, msg.Data)
	if err != nil {
		if dc != nil {
			_ = dc.Close()
		}
		p.postEvent(rtcPeerEvent{kind: rtcEventDataChannelFail})
		return
	}
	if err := dispatchRTCDataChannelEvent(p.mgr.bridge(), p.key.session, p.key.tab, ev); err != nil {
		if dc != nil {
			_ = dc.Close()
		}
		p.postEvent(rtcPeerEvent{kind: rtcEventDataChannelFail})
		return
	}
	switch ev.Kind {
	case nodeproto.PreviewInputEventDegrade:
		p.postEvent(rtcPeerEvent{kind: rtcEventDataChannelDegrade, reason: string(ev.Reason)})
	case "heartbeat":
		if dc != nil {
			if b, err := json.Marshal(nodeproto.PreviewInputEvent{Kind: "heartbeat", Seq: ev.Seq}); err == nil {
				_ = dc.SendText(string(b))
			}
		}
	}
}
