package nodescreen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type rtcTestHost struct {
	bridge screenport.PreviewInputBridge
}

func (h rtcTestHost) Logf() func(string, ...any)                        { return func(string, ...any) {} }
func (h rtcTestHost) Streams() screenport.StreamHost                    { return nil }
func (h rtcTestHost) AwakeWatch() func()                                { return func() {} }
func (h rtcTestHost) Session(string) screenport.Session                 { return nil }
func (h rtcTestHost) PreviewInputBridge() screenport.PreviewInputBridge { return h.bridge }

var _ screenport.PreviewRTCSignaler = (*Service)(nil)
var _ screenport.PreviewRTCAdmission = (*Service)(nil)

func newRTCTestService(bridge screenport.PreviewInputBridge) *Service {
	return New(rtcTestHost{bridge: bridge})
}

func rtcRPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func rtcTestCandidate() *nodeproto.PreviewRTCICECandidate {
	mid := "0"
	idx := uint16(0)
	return &nodeproto.PreviewRTCICECandidate{
		Candidate:     "candidate:1 1 udp 2122260223 127.0.0.1 54400 typ host",
		SDPMid:        mid,
		SDPMLineIndex: &idx,
	}
}

func rtcSignal(kind nodeproto.PreviewRTCSignalKind, session, tab string, epoch, generation uint64) nodeproto.PreviewRTCSignal {
	sig := nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion, Kind: kind,
		Session: nodeproto.PreviewSessionID(session), Tab: nodeproto.PreviewTabID(tab), Epoch: epoch, Generation: generation,
	}
	switch kind {
	case nodeproto.PreviewRTCSignalOffer, nodeproto.PreviewRTCSignalAnswer:
		sig.SDP = "v=0\r\n"
	case nodeproto.PreviewRTCSignalCandidate:
		sig.Candidate = rtcTestCandidate()
	case nodeproto.PreviewRTCSignalDegrade:
		sig.Degrade = &nodeproto.PreviewRTCDegrade{Reason: nodeproto.PreviewRTCDegradeError}
	}
	return sig
}

func rtcPeerForTest(t *testing.T, svc *Service, key rtcPeerKey) *rtcPeer {
	t.Helper()
	m := svc.rtcManager()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peers[key]
}

func rtcPeerSnapshotForTest(svc *Service, key rtcPeerKey) (rtcPeerSnapshot, bool) {
	m := svc.rtcManager()
	m.mu.Lock()
	p := m.peers[key]
	m.mu.Unlock()
	if p == nil {
		return rtcPeerSnapshot{}, false
	}
	return p.snapshot(), true
}

func TestRTCSignalFixtureReplay(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "spec", "fixtures", "preview-rtc", "signaling.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int `json:"version"`
		Cases   []struct {
			Name    string          `json:"name"`
			Valid   bool            `json:"valid"`
			Error   string          `json:"error"`
			Payload json.RawMessage `json:"payload"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != nodeproto.PreviewRTCSignalVersion || len(fixture.Cases) == 0 {
		t.Fatalf("signaling fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var sig nodeproto.PreviewRTCSignal
			if err := json.Unmarshal(tc.Payload, &sig); err != nil {
				t.Fatalf("fixture payload does not decode into the typed envelope: %v", err)
			}
			err := validateRTCSignal(sig)
			if tc.Valid {
				if err != nil {
					t.Fatalf("valid fixture rejected: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("invalid fixture accepted: %+v", sig)
			}
			if tc.Error == "" || !strings.Contains(err.Error(), tc.Error) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.Error)
			}
		})
	}
}

func TestRTCFSMFixtureReplay(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "spec", "fixtures", "preview-rtc", "fsm-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int `json:"version"`
		Cases   []struct {
			Name      string `json:"name"`
			Capable   bool   `json:"capable"`
			TimeoutMS int    `json:"timeout_ms"`
			Initial   struct {
				State  string `json:"state"`
				Reason string `json:"reason"`
			} `json:"initial"`
			Steps []struct {
				Op            string  `json:"op"`
				AtMS          int64   `json:"at_ms"`
				Epoch         uint64  `json:"epoch"`
				Generation    uint64  `json:"generation"`
				DegradeReason string  `json:"degrade_reason"`
				State         string  `json:"state"`
				Reason        *string `json:"reason"`
				Accepted      *bool   `json:"accepted"`
				Changed       *bool   `json:"changed"`
			} `json:"steps"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("fsm fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	base := time.Unix(0, 0).UTC()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			f := newRTCFSM(tc.Capable, time.Duration(tc.TimeoutMS)*time.Millisecond)
			initial := f.snapshot()
			if string(initial.State) != tc.Initial.State || initial.Reason != tc.Initial.Reason {
				t.Fatalf("initial = %s/%q, want %s/%q", initial.State, initial.Reason, tc.Initial.State, tc.Initial.Reason)
			}
			lastRank := rtcTestStateRank(initial.State)
			for i, step := range tc.Steps {
				at := base.Add(time.Duration(step.AtMS) * time.Millisecond)
				var res rtcFSMStep
				switch step.Op {
				case "offer":
					res = f.offer(at, step.Epoch, step.Generation)
				case "answer":
					res = f.answer(at, step.Epoch, step.Generation)
				case "candidate":
					res = f.candidate(at, step.Epoch, step.Generation)
				case "connected":
					res = f.connected(at, step.Epoch, step.Generation)
				case "degrade":
					res = f.degrade(at, step.Epoch, step.Generation, step.DegradeReason)
				case "tick":
					res = f.tick(at)
				case "close":
					res = f.close()
				default:
					t.Fatalf("step %d: unknown op %q", i, step.Op)
				}
				snap := f.snapshot()
				if string(snap.State) != step.State {
					t.Fatalf("step %d (%s): state = %s, want %s", i, step.Op, snap.State, step.State)
				}
				rank := rtcTestStateRank(snap.State)
				if rank < lastRank {
					t.Fatalf("step %d (%s): state rank fell from %d to %d", i, step.Op, lastRank, rank)
				}
				lastRank = rank
				if step.Reason != nil && snap.Reason != *step.Reason {
					t.Fatalf("step %d (%s): reason = %q, want %q", i, step.Op, snap.Reason, *step.Reason)
				}
				if step.Accepted != nil && res.Accepted != *step.Accepted {
					t.Fatalf("step %d (%s): accepted = %v, want %v", i, step.Op, res.Accepted, *step.Accepted)
				}
				if step.Changed != nil && res.Changed != *step.Changed {
					t.Fatalf("step %d (%s): changed = %v, want %v", i, step.Op, res.Changed, *step.Changed)
				}
			}
		})
	}
}

func rtcTestStateRank(state nodeproto.PreviewRTCState) int {
	switch state {
	case nodeproto.PreviewRTCStateIdle:
		return 0
	case nodeproto.PreviewRTCStateConnecting:
		return 1
	case nodeproto.PreviewRTCStateWebRTC:
		return 2
	case nodeproto.PreviewRTCStateDegradedCDP:
		return 3
	case nodeproto.PreviewRTCStateClosed:
		return 4
	}
	return -1
}

func TestRTCPeerInvalidSignalReturnsStructuredRPCError(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	bridge := newRTCTestBridge(key)
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	bad := []nodeproto.PreviewRTCSignal{
		{Version: 2, Kind: nodeproto.PreviewRTCSignalOffer, Session: "v1", Tab: "tab-1", Epoch: 1, Generation: 1, SDP: "v=0\r\n"},
		{Version: 1, Kind: nodeproto.PreviewRTCSignalOffer, Session: "", Tab: "tab-1", Epoch: 1, Generation: 1, SDP: "v=0\r\n"},
		{Version: 1, Kind: "bye", Session: "v1", Tab: "tab-1", Epoch: 1, Generation: 1},
		{Version: 1, Kind: nodeproto.PreviewRTCSignalOffer, Session: "v1", Tab: "tab-1", Epoch: 0, Generation: 1, SDP: "v=0\r\n"},
	}
	for _, sig := range bad {
		if _, err := svc.Signal(context.Background(), sig); rtcRPCCode(err) != "invalid_argument" {
			t.Fatalf("Signal(%+v) error = %v, want invalid_argument", sig, err)
		}
	}
	if svc.rtcManager().peerCount() != 0 || bridge.boundCount() != 0 {
		t.Fatalf("invalid signals created peers: peers=%d bound=%d", svc.rtcManager().peerCount(), bridge.boundCount())
	}
	// Unknown tab fails closed before creating a peer.
	if _, err := svc.Signal(context.Background(), rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "missing", 1, 1)); rtcRPCCode(err) != "not_found" {
		t.Fatalf("unknown tab error = %v, want not_found", err)
	}
}

func TestRTCPeerStaleAndPerSessionOrdering(t *testing.T) {
	k1 := rtcPeerKey{session: "v1", tab: "tab-1"}
	k2 := rtcPeerKey{session: "v1", tab: "tab-2"}
	bridge := newRTCTestBridge(k1, k2)
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	ctx := context.Background()

	// First tab accepts epoch 2 generation 5 and degrades.
	res, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalDegrade, "v1", "tab-1", 2, 5))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP || res.Transport != nodeproto.PreviewRTCTransportCDP {
		t.Fatalf("degrade = %+v, %v", res, err)
	}
	// Same pair, older epoch and older generation are stale for the whole session, including another tab.
	for _, stale := range []nodeproto.PreviewRTCSignal{
		rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-1", 2, 5),
		rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-2", 1, 99),
		rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-2", 2, 4),
	} {
		res, err := svc.Signal(ctx, stale)
		if err != nil || res.Accepted || res.Epoch != 2 || res.Generation != 5 {
			t.Fatalf("stale signal %+v = %+v, %v, want accepted=false at 2/5", stale, res, err)
		}
	}
	// A strictly newer pair is accepted on the second tab and never resurrects the degraded first tab.
	res, err = svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-2", 2, 6))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateIdle {
		t.Fatalf("fresh candidate on tab-2 = %+v, %v", res, err)
	}
	res, err = svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalOffer, "v1", "tab-1", 3, 1))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP || res.Fallback != nodeproto.PreviewRTCFallbackError {
		t.Fatalf("offer after degrade = %+v, %v", res, err)
	}
}

func TestRTCPeerUnknownTabDoesNotAllocateSessionState(t *testing.T) {
	bridge := newRTCTestBridge()
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	ctx := context.Background()
	for i := 0; i < rtcMaxSessions*2; i++ {
		session := "unknown-" + strconv.Itoa(i)
		if _, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, session, "missing", 1, 1)); rtcRPCCode(err) != "not_found" {
			t.Fatalf("unknown tab signal %d error = %v, want not_found", i, err)
		}
	}
	if got := svc.rtcManager().sessionCount(); got != 0 {
		t.Fatalf("unknown tabs left %d session ordering entries, want 0", got)
	}
	if got := svc.rtcManager().peerCount(); got != 0 {
		t.Fatalf("unknown tabs left %d peers, want 0", got)
	}
}

func TestRTCPeerBoundsSessionOrderingTombstones(t *testing.T) {
	activeKey := rtcPeerKey{session: "active", tab: "tab-1"}
	bridge := newRTCTestBridge(activeKey)
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	ctx := context.Background()

	res, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "active", "tab-1", 1, 1))
	if err != nil || !res.Accepted {
		t.Fatalf("active session signal = %+v, %v", res, err)
	}
	var first, last string
	for i := 0; i < rtcMaxSessions*2; i++ {
		session := "closed-" + strconv.Itoa(i)
		if first == "" {
			first = session
		}
		last = session
		key := rtcPeerKey{session: nodeproto.PreviewSessionID(session), tab: "tab-1"}
		bridge.mu.Lock()
		bridge.tabs[key] = true
		bridge.mu.Unlock()
		res, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, session, "tab-1", 1, 1))
		if err != nil || !res.Accepted {
			t.Fatalf("session %d signal = %+v, %v", i, res, err)
		}
		bridge.closeTab(nodeproto.PreviewSessionID(session), "tab-1")
		if got := svc.rtcManager().sessionCount(); got > rtcMaxSessions {
			t.Fatalf("session tombstone count after %d closed sessions = %d, cap %d", i+1, got, rtcMaxSessions)
		}
	}
	if got := svc.rtcManager().sessionCount(); got != rtcMaxSessions {
		t.Fatalf("retained tombstones = %d, want %d", got, rtcMaxSessions)
	}
	if got := svc.rtcManager().peerCount(); got != 1 {
		t.Fatalf("active peer count = %d, want 1", got)
	}
	// The oldest tombstone was evicted, so an old pair is treated as a new session and rejected for the closed tab.
	if _, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, first, "tab-1", 1, 1)); rtcRPCCode(err) != "not_found" {
		t.Fatalf("evicted tombstone signal error = %v, want not_found", err)
	}
	// The newest closed session keeps its counters and still rejects a replayed stale pair.
	res, err = svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, last, "tab-1", 1, 1))
	if err != nil || res.Accepted || res.Epoch != 1 || res.Generation != 1 {
		t.Fatalf("retained tombstone stale signal = %+v, %v, want accepted=false at 1/1", res, err)
	}
	// The active session was never evicted and still enforces monotonic ordering.
	res, err = svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "active", "tab-1", 1, 1))
	if err != nil || res.Accepted || res.Epoch != 1 || res.Generation != 1 {
		t.Fatalf("active session stale signal = %+v, %v, want accepted=false at 1/1", res, err)
	}
	res, err = svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "active", "tab-1", 1, 2))
	if err != nil || !res.Accepted {
		t.Fatalf("active session fresh signal = %+v, %v", res, err)
	}
	svc.EndAll()
	if got := svc.rtcManager().sessionCount(); got != 0 {
		t.Fatalf("EndAll left %d session ordering entries, want 0", got)
	}
}

func TestRTCPeerTimeoutDegradesToCDP(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	bridge := newRTCTestBridge(key)
	svc := newRTCTestService(bridge)
	svc.rtcTimeout = 60 * time.Millisecond
	defer svc.EndAll()
	if got := svc.rtcManager().timeout(); got != svc.rtcTimeout {
		t.Fatalf("test timeout override = %s, want %s", got, svc.rtcTimeout)
	}
	res, err := svc.Signal(context.Background(), rtcSignal(nodeproto.PreviewRTCSignalAnswer, "v1", "tab-1", 1, 1))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting {
		t.Fatalf("answer = %+v, %v", res, err)
	}
	eventually(t, "connect timeout transitions to degraded_cdp/ice_timeout", func() bool {
		snap, ok := rtcPeerSnapshotForTest(svc, key)
		return ok && snap.State == nodeproto.PreviewRTCStateDegradedCDP && snap.Reason == string(nodeproto.PreviewRTCFallbackICETimeout)
	})
	res, err = svc.Signal(context.Background(), rtcSignal(nodeproto.PreviewRTCSignalOffer, "v1", "tab-1", 2, 1))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP ||
		res.Transport != nodeproto.PreviewRTCTransportCDP || res.Fallback != nodeproto.PreviewRTCFallbackICETimeout || res.AnswerSDP != "" {
		t.Fatalf("offer after timeout = %+v, %v", res, err)
	}
	// Default timeout stays the contract's 4 s.
	plain := newRTCTestService(nil)
	defer plain.EndAll()
	if got := plain.rtcManager().timeout(); got != 4*time.Second {
		t.Fatalf("default connect timeout = %s, want 4s", got)
	}
	if screenport.PreviewRTCConnectTimeout != 4*time.Second {
		t.Fatalf("PreviewRTCConnectTimeout = %s, want 4s", screenport.PreviewRTCConnectTimeout)
	}
}

func TestRTCPeerBoundsPeersAndCandidates(t *testing.T) {
	keys := make([]rtcPeerKey, 0, rtcMaxPeers+1)
	for i := 0; i < rtcMaxPeers+1; i++ {
		keys = append(keys, rtcPeerKey{session: "s", tab: nodeproto.PreviewTabID("tab-" + string(rune('a'+i)))})
	}
	bridge := newRTCTestBridge(keys...)
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	ctx := context.Background()
	for i := 0; i < rtcMaxPeers; i++ {
		res, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "s", string(keys[i].tab), uint64(i+1), 1))
		if err != nil || !res.Accepted {
			t.Fatalf("peer %d: %+v, %v", i, res, err)
		}
	}
	if _, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "s", string(keys[rtcMaxPeers].tab), 100, 1)); rtcRPCCode(err) != "resource_exhausted" {
		t.Fatalf("peer cap error = %v, want resource_exhausted", err)
	}
	svc.EndAll()
	if svc.rtcManager().peerCount() != 0 || bridge.boundCount() != 0 {
		t.Fatalf("EndAll left peers=%d bound=%d", svc.rtcManager().peerCount(), bridge.boundCount())
	}

	// Candidate flood: bounded pending candidates degrade the peer instead of growing memory.
	key := rtcPeerKey{session: "c", tab: "tab-1"}
	cb := newRTCTestBridge(key)
	cs := newRTCTestService(cb)
	defer cs.EndAll()
	var lastErr error
	for i := 1; i <= rtcMaxRemoteCandidates+1; i++ {
		_, lastErr = cs.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "c", "tab-1", 1, uint64(i)))
	}
	if rtcRPCCode(lastErr) != "resource_exhausted" {
		t.Fatalf("candidate cap error = %v, want resource_exhausted", lastErr)
	}
	snap, ok := rtcPeerSnapshotForTest(cs, key)
	if !ok || snap.State != nodeproto.PreviewRTCStateDegradedCDP || snap.Reason != string(nodeproto.PreviewRTCFallbackError) {
		t.Fatalf("candidate flood snapshot = %+v/%v", snap, ok)
	}
}

func TestRTCPeerTabCloseAndEndAllTeardown(t *testing.T) {
	k1 := rtcPeerKey{session: "v1", tab: "tab-1"}
	k2 := rtcPeerKey{session: "v2", tab: "tab-1"}
	k3 := rtcPeerKey{session: "v3", tab: "tab-1"}
	bridge := newRTCTestBridge(k1, k2, k3)
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	ctx := context.Background()
	for _, key := range []rtcPeerKey{k1, k2, k3} {
		res, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalAnswer, string(key.session), string(key.tab), 1, 1))
		if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting {
			t.Fatalf("connect %+v = %+v, %v", key, res, err)
		}
	}
	p1 := rtcPeerForTest(t, svc, k1)
	if p1 == nil {
		t.Fatal("no peer for tab-1")
	}
	bridge.closeTab("v1", "tab-1")
	select {
	case <-p1.done:
	case <-time.After(3 * time.Second):
		t.Fatal("tab close did not close the bound peer")
	}
	if !p1.isClosed() || svc.rtcManager().peerCount() != 2 || bridge.boundCount() != 2 {
		t.Fatalf("after tab close closed=%v peers=%d bound=%d", p1.isClosed(), svc.rtcManager().peerCount(), bridge.boundCount())
	}
	if _, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-1", 2, 1)); rtcRPCCode(err) != "not_found" {
		t.Fatalf("signal to closed tab error = %v, want not_found", err)
	}
	p2 := rtcPeerForTest(t, svc, k2)
	p3 := rtcPeerForTest(t, svc, k3)
	svc.EndAll()
	for _, p := range []*rtcPeer{p2, p3} {
		if p == nil {
			t.Fatal("missing peer before EndAll")
		}
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
			t.Fatal("EndAll did not close a peer")
		}
	}
	if svc.rtcManager().peerCount() != 0 || bridge.boundCount() != 0 {
		t.Fatalf("EndAll left peers=%d bound=%d", svc.rtcManager().peerCount(), bridge.boundCount())
	}
	// The service remains usable after EndAll and starts fresh ordering state.
	res, err := svc.Signal(ctx, rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v2", "tab-1", 1, 1))
	if err != nil || !res.Accepted {
		t.Fatalf("signal after EndAll = %+v, %v", res, err)
	}
}

type blockingRTCBindBridge struct {
	*rtcTestBridge
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingRTCBindBridge) BindPreviewRTCPeer(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, closeFn func()) (func(), error) {
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	return b.rtcTestBridge.BindPreviewRTCPeer(session, tab, closeFn)
}

// Signaling admission is fenced against the disable/EndAll transition: an admission already in progress finishes
// registration before disable returns, EndAll closes it, no new peer is admitted while off, and re-enabling resumes
// cleanly with fresh ordering state.
func TestRTCSignalAdmissionSynchronizedWithDisableAndEndAll(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	base := newRTCTestBridge(key)
	bridge := &blockingRTCBindBridge{rtcTestBridge: base, entered: make(chan struct{}), release: make(chan struct{})}
	svc := newRTCTestService(bridge)
	svc.rtcTimeout = time.Hour

	signalDone := make(chan error, 1)
	go func() {
		res, err := svc.Signal(context.Background(), rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-1", 1, 1))
		if err != nil {
			if rtcRPCCode(err) == "unavailable" {
				signalDone <- nil // EndAll closed the admitted peer before the command completed
				return
			}
			signalDone <- err
			return
		}
		if !res.OK || !res.Accepted {
			signalDone <- fmt.Errorf("in-flight signal result = %+v", res)
			return
		}
		signalDone <- nil
	}()
	select {
	case <-bridge.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight signal never reached admission")
	}

	disableDone := make(chan struct{})
	go func() {
		svc.SetPreviewRTCActive(false)
		svc.EndAll()
		close(disableDone)
	}()
	select {
	case <-disableDone:
		t.Fatal("disable completed while a signaling admission was in flight")
	case <-time.After(25 * time.Millisecond):
	}
	close(bridge.release)
	if err := <-signalDone; err != nil {
		t.Fatalf("in-flight signal: %v", err)
	}
	select {
	case <-disableDone:
	case <-time.After(5 * time.Second):
		t.Fatal("disable and EndAll did not complete")
	}
	if peers := svc.rtcManager().peerCount(); peers != 0 {
		t.Fatalf("peers after disable = %d, want 0", peers)
	}
	if bound := base.boundCount(); bound != 0 {
		t.Fatalf("bound closers after disable = %d, want 0", bound)
	}
	if _, err := svc.Signal(context.Background(), rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-1", 2, 1)); rtcRPCCode(err) != "unavailable" {
		t.Fatalf("signal while disabled error = %v, want unavailable", err)
	}

	svc.SetPreviewRTCActive(true)
	res, err := svc.Signal(context.Background(), rtcSignal(nodeproto.PreviewRTCSignalCandidate, "v1", "tab-1", 1, 1))
	if err != nil || !res.Accepted || res.Epoch != 1 || res.Generation != 1 {
		t.Fatalf("signal after re-enable = %+v, %v, want accepted 1/1", res, err)
	}
	if peers := svc.rtcManager().peerCount(); peers != 1 {
		t.Fatalf("peers after re-enable = %d, want 1", peers)
	}
	svc.EndAll()
	if peers := svc.rtcManager().peerCount(); peers != 0 {
		t.Fatalf("peers after final EndAll = %d, want 0", peers)
	}
}

func TestRTCPeerDataChannelDegradeEventTeardown(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	bridge := newRTCTestBridge(key)
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	if _, err := svc.Signal(context.Background(), rtcSignal(nodeproto.PreviewRTCSignalAnswer, "v1", "tab-1", 1, 1)); err != nil {
		t.Fatal(err)
	}
	p := rtcPeerForTest(t, svc, key)
	if p == nil {
		t.Fatal("missing peer")
	}
	p.postEvent(rtcPeerEvent{kind: rtcEventDataChannelDegrade, reason: string(nodeproto.PreviewRTCFallbackUnsupported)})
	eventually(t, "data channel degrade transitions to degraded_cdp", func() bool {
		snap, ok := rtcPeerSnapshotForTest(svc, key)
		return ok && snap.State == nodeproto.PreviewRTCStateDegradedCDP && snap.Reason == string(nodeproto.PreviewRTCFallbackUnsupported)
	})
}

func candidateFromInit(init webrtc.ICECandidateInit) nodeproto.PreviewRTCICECandidate {
	c := nodeproto.PreviewRTCICECandidate{Candidate: init.Candidate}
	if init.SDPMid != nil {
		c.SDPMid = *init.SDPMid
	}
	if init.SDPMLineIndex != nil {
		idx := *init.SDPMLineIndex
		c.SDPMLineIndex = &idx
	}
	if init.UsernameFragment != nil {
		c.UsernameFragment = *init.UsernameFragment
	}
	return c
}

func TestRTCLoopbackDataChannelIntegration(t *testing.T) {
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	bridge := newRTCTestBridge(key)
	svc := newRTCTestService(bridge)
	defer svc.EndAll()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	api, err := defaultRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	client, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	clientCandidates := make(chan webrtc.ICECandidateInit, 64)
	client.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		select {
		case clientCandidates <- c.ToJSON():
		default:
		}
	})
	dc, err := client.CreateDataChannel(rtcDataChannelInput, nil)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	var openOnce sync.Once
	dc.OnOpen(func() { openOnce.Do(func() { close(opened) }) })
	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}

	res, err := svc.Signal(ctx, nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalOffer,
		Session: "v1", Tab: "tab-1", Epoch: 1, Generation: 1, SDP: offer.SDP,
	})
	if err != nil {
		t.Fatalf("offer signal: %v", err)
	}
	if !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting || res.AnswerSDP == "" || len(res.Candidates) == 0 {
		t.Fatalf("offer result = %+v", res)
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: res.AnswerSDP}); err != nil {
		t.Fatalf("set remote answer: %v", err)
	}
	for _, c := range res.Candidates {
		if err := client.AddICECandidate(candidateInit(c)); err != nil {
			t.Fatalf("add node candidate %+v: %v", c, err)
		}
	}

	var genMu sync.Mutex
	generation := uint64(1)
	nextGeneration := func() uint64 {
		genMu.Lock()
		defer genMu.Unlock()
		generation++
		return generation
	}
	stopTrickle := make(chan struct{})
	trickleDone := make(chan struct{})
	trickleErr := make(chan error, 1)
	go func() {
		defer close(trickleDone)
		for {
			select {
			case <-stopTrickle:
				return
			case init := <-clientCandidates:
				sig := nodeproto.PreviewRTCSignal{
					Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalCandidate,
					Session: "v1", Tab: "tab-1", Epoch: 1, Generation: nextGeneration(),
					Candidate: rtcTestCandidateFromValue(candidateFromInit(init)),
				}
				if _, err := svc.Signal(ctx, sig); err != nil {
					select {
					case trickleErr <- err:
					default:
					}
					return
				}
			}
		}
	}()

	select {
	case <-opened:
	case <-time.After(10 * time.Second):
		t.Fatal("client DataChannel never opened")
	}
	waitWithin(t, 5*time.Second, "node peer reaches webrtc", func() bool {
		snap, ok := rtcPeerSnapshotForTest(svc, key)
		return ok && snap.State == nodeproto.PreviewRTCStateWebRTC
	})
	if err := dc.SendText(`{"t":"mouse","type":"down","x":10,"y":20,"button":"left","buttons":1,"clicks":1}`); err != nil {
		t.Fatalf("send mouse: %v", err)
	}
	waitWithin(t, 5*time.Second, "mouse event delivered to bridge", func() bool {
		for _, ev := range bridge.deliveredEvents() {
			if ev.Kind == "mouse" && ev.Type == "down" && ev.X == 10 && ev.Y == 20 && ev.Button == "left" {
				return true
			}
		}
		return false
	})
	binaryEv := nodeproto.PreviewInputEvent{Kind: "resize", W: 500, H: 600, DPR: 2}
	frame, err := encodeRTCDataChannelBinary(binaryEv)
	if err != nil {
		t.Fatal(err)
	}
	if err := dc.Send(frame); err != nil {
		t.Fatalf("send binary resize: %v", err)
	}
	waitWithin(t, 5*time.Second, "binary resize event delivered to bridge", func() bool {
		for _, ev := range bridge.deliveredEvents() {
			if ev.Kind == "resize" && ev.W == 500 && ev.H == 600 && ev.DPR == 2 {
				return true
			}
		}
		return false
	})
	close(stopTrickle)
	<-trickleDone
	select {
	case err := <-trickleErr:
		t.Fatalf("trickle candidate signal failed: %v", err)
	default:
	}

	// Explicit degrade tears the peer down one-way to CDP.
	degrade, err := svc.Signal(ctx, nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalDegrade,
		Session: "v1", Tab: "tab-1", Epoch: 2, Generation: 1,
		Degrade: &nodeproto.PreviewRTCDegrade{Reason: nodeproto.PreviewRTCDegradeError, Detail: "viewer chose cdp"},
	})
	if err != nil || !degrade.Accepted || degrade.State != nodeproto.PreviewRTCStateDegradedCDP ||
		degrade.Transport != nodeproto.PreviewRTCTransportCDP || degrade.Fallback != nodeproto.PreviewRTCFallbackError {
		t.Fatalf("degrade result = %+v, %v", degrade, err)
	}
	after, err := svc.Signal(ctx, nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalOffer,
		Session: "v1", Tab: "tab-1", Epoch: 3, Generation: 1, SDP: offer.SDP,
	})
	if err != nil || !after.Accepted || after.State != nodeproto.PreviewRTCStateDegradedCDP || after.AnswerSDP != "" {
		t.Fatalf("offer after degrade = %+v, %v", after, err)
	}
	svc.EndAll()
	if svc.rtcManager().peerCount() != 0 || bridge.boundCount() != 0 {
		t.Fatalf("EndAll left peers=%d bound=%d", svc.rtcManager().peerCount(), bridge.boundCount())
	}
}

func rtcTestCandidateFromValue(c nodeproto.PreviewRTCICECandidate) *nodeproto.PreviewRTCICECandidate {
	return &c
}

// rapidRTCFMReference is an independent reference model for the preview transport state machine. It is written
// from the fixture contract rather than calling the production FSM or its comparison helpers, so property tests
// catch drift in either implementation.
type rapidRTCFMReference struct {
	timeout     time.Duration
	state       string
	reason      string
	epoch       uint64
	generation  uint64
	now         time.Time
	hasNow      bool
	deadline    time.Time
	hasDeadline bool
}

func newRapidRTCFMReference(capable bool, timeoutMS int) *rapidRTCFMReference {
	r := &rapidRTCFMReference{timeout: time.Duration(timeoutMS) * time.Millisecond, state: "idle"}
	if !capable {
		r.state = "degraded_cdp"
		r.reason = "capability_absent"
	}
	return r
}

func (r *rapidRTCFMReference) isFallbackReason(reason string) bool {
	switch reason {
	case "capability_absent", "ice_timeout", "error", "unsupported":
		return true
	}
	return false
}

func (r *rapidRTCFMReference) advance(at time.Time) {
	if !r.hasNow || at.After(r.now) {
		r.now = at
		r.hasNow = true
	}
	if r.state == "connecting" && !r.now.Before(r.deadline) {
		r.state = "degraded_cdp"
		r.reason = "ice_timeout"
		r.deadline = time.Time{}
		r.hasDeadline = false
	}
}

func (r *rapidRTCFMReference) step(op string, at time.Time, epoch, generation uint64, reason string) rtcFSMStep {
	from := r.state
	if op == "close" {
		if r.state != "closed" {
			r.state = "closed"
			r.reason = "closed"
			r.deadline = time.Time{}
			r.hasDeadline = false
		}
		return rtcFSMStep{From: nodeproto.PreviewRTCState(from), To: nodeproto.PreviewRTCState(r.state), Accepted: true, Changed: from != r.state, Reason: r.reason, Epoch: r.epoch, Generation: r.generation}
	}
	r.advance(at)
	changed := from != r.state
	if op == "tick" {
		return rtcFSMStep{From: nodeproto.PreviewRTCState(from), To: nodeproto.PreviewRTCState(r.state), Accepted: true, Changed: changed, Reason: r.reason, Epoch: r.epoch, Generation: r.generation}
	}
	fresh := epoch > 0 && generation > 0 && (epoch > r.epoch || epoch == r.epoch && generation > r.generation)
	accepted := r.state != "closed" && fresh
	if accepted {
		r.epoch, r.generation = epoch, generation
		switch op {
		case "offer", "answer":
			if r.state == "idle" {
				r.state = "connecting"
				r.reason = ""
				r.deadline = r.now.Add(r.timeout)
				r.hasDeadline = true
			}
		case "candidate":
		case "connected":
			if r.state == "idle" || r.state == "connecting" {
				r.state = "webrtc"
				r.reason = ""
				r.deadline = time.Time{}
				r.hasDeadline = false
			}
		case "degrade":
			if r.state != "degraded_cdp" {
				if !r.isFallbackReason(reason) {
					reason = "error"
				}
				r.state = "degraded_cdp"
				r.reason = reason
				r.deadline = time.Time{}
				r.hasDeadline = false
			}
		}
	}
	return rtcFSMStep{From: nodeproto.PreviewRTCState(from), To: nodeproto.PreviewRTCState(r.state), Accepted: accepted, Changed: from != r.state, Reason: r.reason, Epoch: r.epoch, Generation: r.generation}
}

func rapidRTCStateRank(state string) int {
	switch state {
	case "idle":
		return 0
	case "connecting":
		return 1
	case "webrtc":
		return 2
	case "degraded_cdp":
		return 3
	case "closed":
		return 4
	}
	return -1
}

type rapidRTCStep struct {
	op            string
	atMS          int64
	epoch         uint64
	generation    uint64
	degradeReason string
}

func drawRapidRTCStep(rt *rapid.T) rapidRTCStep {
	return rapidRTCStep{
		op:            rapid.SampledFrom([]string{"offer", "answer", "candidate", "connected", "degrade", "tick", "close"}).Draw(rt, "op"),
		atMS:          rapid.Int64Range(0, 12000).Draw(rt, "at_ms"),
		epoch:         uint64(rapid.IntRange(0, 4).Draw(rt, "epoch")),
		generation:    uint64(rapid.IntRange(0, 4).Draw(rt, "generation")),
		degradeReason: rapid.SampledFrom([]string{"capability_absent", "ice_timeout", "error", "unsupported", "hub_legacy", "unknown", ""}).Draw(rt, "degrade_reason"),
	}
}

func TestRapidRTCFSMMatchesIndependentOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		capable := rapid.Bool().Draw(rt, "capable")
		timeoutMS := rapid.SampledFrom([]int{1, 25, 4000}).Draw(rt, "timeout_ms")
		steps := rapid.SliceOfN(rapid.Custom(drawRapidRTCStep), 1, 36).Draw(rt, "steps")
		fsm := newRTCFSM(capable, time.Duration(timeoutMS)*time.Millisecond)
		oracle := newRapidRTCFMReference(capable, timeoutMS)
		base := time.Unix(0, 0).UTC()

		snap := fsm.snapshot()
		if string(snap.State) != oracle.state || snap.Reason != oracle.reason {
			rt.Fatalf("initial snapshot = %s/%q, oracle = %s/%q", snap.State, snap.Reason, oracle.state, oracle.reason)
		}
		lastRank := rapidRTCStateRank(string(snap.State))
		for i, s := range steps {
			at := base.Add(time.Duration(s.atMS) * time.Millisecond)
			var got rtcFSMStep
			switch s.op {
			case "offer":
				got = fsm.offer(at, s.epoch, s.generation)
			case "answer":
				got = fsm.answer(at, s.epoch, s.generation)
			case "candidate":
				got = fsm.candidate(at, s.epoch, s.generation)
			case "connected":
				got = fsm.connected(at, s.epoch, s.generation)
			case "degrade":
				got = fsm.degrade(at, s.epoch, s.generation, s.degradeReason)
			case "tick":
				got = fsm.tick(at)
			case "close":
				got = fsm.close()
			default:
				rt.Fatalf("step %d: unknown op %q", i, s.op)
			}
			want := oracle.step(s.op, at, s.epoch, s.generation, s.degradeReason)
			if got.From != want.From || got.To != want.To || got.Accepted != want.Accepted || got.Changed != want.Changed || got.Reason != want.Reason {
				rt.Fatalf("step %d %s: got %+v, oracle %+v", i, s.op, got, want)
			}
			snap = fsm.snapshot()
			if string(snap.State) != oracle.state || snap.Reason != oracle.reason {
				rt.Fatalf("step %d %s: snapshot %+v, oracle %s/%q", i, s.op, snap, oracle.state, oracle.reason)
			}
			if snap.Epoch != oracle.epoch || snap.Generation != oracle.generation {
				rt.Fatalf("step %d %s: counters %d/%d, oracle %d/%d", i, s.op, snap.Epoch, snap.Generation, oracle.epoch, oracle.generation)
			}
			rank := rapidRTCStateRank(string(snap.State))
			if rank < lastRank {
				rt.Fatalf("step %d %s: state rank fell from %d to %d (%s)", i, s.op, lastRank, rank, snap.State)
			}
			lastRank = rank
			if snap.State == "connecting" {
				dl, ok := fsm.connectDeadline()
				if !ok || !oracle.hasDeadline || !dl.Equal(oracle.deadline) {
					rt.Fatalf("step %d %s: deadline = %v/%v, oracle %v/%v", i, s.op, dl, ok, oracle.deadline, oracle.hasDeadline)
				}
			} else if _, ok := fsm.connectDeadline(); ok {
				rt.Fatalf("step %d %s: connecting deadline reported in state %s", i, s.op, snap.State)
			}
			if snap.State == "degraded_cdp" || snap.State == "closed" {
				wantReason := oracle.reason
				if snap.Reason != wantReason {
					rt.Fatalf("step %d %s: terminal reason %q, oracle %q", i, s.op, snap.Reason, wantReason)
				}
			}
		}
	})
}

func TestRapidRTCConnectTimeoutDegradesToCDP(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		timeoutMS := rapid.SampledFrom([]int{1, 50, 4000}).Draw(rt, "timeout_ms")
		epoch := uint64(rapid.IntRange(1, 5).Draw(rt, "epoch"))
		generation := uint64(rapid.IntRange(1, 5).Draw(rt, "generation"))
		deltaMS := rapid.SampledFrom([]int64{
			int64(timeoutMS) - 1,
			int64(timeoutMS),
			int64(timeoutMS) + 1,
			0,
			int64(timeoutMS) * 2,
		}).Draw(rt, "delta_ms")
		startMS := rapid.Int64Range(0, 5000).Draw(rt, "start_ms")
		base := time.Unix(0, 0).UTC()
		start := base.Add(time.Duration(startMS) * time.Millisecond)

		fsm := newRTCFSM(true, time.Duration(timeoutMS)*time.Millisecond)
		oracle := newRapidRTCFMReference(true, timeoutMS)
		got := fsm.answer(start, epoch, generation)
		want := oracle.step("answer", start, epoch, generation, "")
		if got.To != "connecting" || !got.Accepted || got.To != want.To {
			rt.Fatalf("answer step = %+v, oracle %+v", got, want)
		}
		at := start.Add(time.Duration(deltaMS) * time.Millisecond)
		got = fsm.tick(at)
		want = oracle.step("tick", at, 0, 0, "")
		if got.To != want.To || got.Reason != want.Reason {
			rt.Fatalf("tick after %dms (timeout %dms) = %+v, oracle %+v", deltaMS, timeoutMS, got, want)
		}
		if deltaMS >= int64(timeoutMS) {
			if snap := fsm.snapshot(); snap.State != "degraded_cdp" || snap.Reason != "ice_timeout" {
				rt.Fatalf("expired connect timeout = %+v, want degraded_cdp/ice_timeout", snap)
			}
			nextEpoch := epoch + 1
			next := fsm.offer(at.Add(time.Millisecond), nextEpoch, 1)
			if next.To != "degraded_cdp" || fsm.snapshot().State != "degraded_cdp" || fsm.snapshot().Reason != "ice_timeout" {
				rt.Fatalf("fresh offer resurrected timed-out peer: %+v / %+v", next, fsm.snapshot())
			}
		} else if snap := fsm.snapshot(); snap.State != "connecting" {
			rt.Fatalf("connect timeout fired early at %dms (timeout %dms): %+v", deltaMS, timeoutMS, snap)
		}
		closed := fsm.close()
		if closed.To != "closed" || !closed.Changed {
			rt.Fatalf("close = %+v", closed)
		}
		again := fsm.close()
		if again.To != "closed" || again.Changed || again.Accepted != true {
			rt.Fatalf("second close = %+v", again)
		}
	})
}

type rapidRTCSessionCounters struct {
	epoch      uint64
	generation uint64
}

type rapidRTCPeerReference struct {
	state  string
	reason string
}

type rapidRTCSignalReference struct {
	sessions map[nodeproto.PreviewSessionID]rapidRTCSessionCounters
	peers    map[rtcPeerKey]*rapidRTCPeerReference
}

func newRapidRTCSignalReference() *rapidRTCSignalReference {
	return &rapidRTCSignalReference{
		sessions: map[nodeproto.PreviewSessionID]rapidRTCSessionCounters{},
		peers:    map[rtcPeerKey]*rapidRTCPeerReference{},
	}
}

func (r *rapidRTCSignalReference) apply(sig nodeproto.PreviewRTCSignal) (accepted bool, state, reason string, epoch, generation uint64) {
	last := r.sessions[sig.Session]
	key := rtcPeerKey{session: sig.Session, tab: sig.Tab}
	peer := r.peers[key]
	fresh := sig.Epoch > 0 && sig.Generation > 0 &&
		(sig.Epoch > last.epoch || sig.Epoch == last.epoch && sig.Generation > last.generation)
	if !fresh {
		if peer == nil {
			return false, "idle", "", last.epoch, last.generation
		}
		return false, peer.state, peer.reason, last.epoch, last.generation
	}
	r.sessions[sig.Session] = rapidRTCSessionCounters{epoch: sig.Epoch, generation: sig.Generation}
	if peer == nil {
		peer = &rapidRTCPeerReference{state: "idle"}
		r.peers[key] = peer
	}
	switch sig.Kind {
	case nodeproto.PreviewRTCSignalAnswer:
		if peer.state == "idle" {
			peer.state = "connecting"
			peer.reason = ""
		}
	case nodeproto.PreviewRTCSignalCandidate:
	case nodeproto.PreviewRTCSignalDegrade:
		if peer.state != "degraded_cdp" {
			reason := "error"
			if sig.Degrade != nil {
				if sig.Degrade.Reason.Valid() {
					reason = string(sig.Degrade.Reason)
				}
			}
			peer.state = "degraded_cdp"
			peer.reason = reason
		}
	}
	return true, peer.state, peer.reason, sig.Epoch, sig.Generation
}

func drawRapidRTCSignal(rt *rapid.T, sessions, tabs []string) nodeproto.PreviewRTCSignal {
	kind := rapid.SampledFrom([]nodeproto.PreviewRTCSignalKind{
		nodeproto.PreviewRTCSignalAnswer,
		nodeproto.PreviewRTCSignalCandidate,
		nodeproto.PreviewRTCSignalDegrade,
	}).Draw(rt, "kind")
	sig := nodeproto.PreviewRTCSignal{
		Version:    nodeproto.PreviewRTCSignalVersion,
		Kind:       kind,
		Session:    nodeproto.PreviewSessionID(rapid.SampledFrom(sessions).Draw(rt, "session")),
		Tab:        nodeproto.PreviewTabID(rapid.SampledFrom(tabs).Draw(rt, "tab")),
		Epoch:      uint64(rapid.IntRange(1, 7).Draw(rt, "epoch")),
		Generation: uint64(rapid.IntRange(1, 7).Draw(rt, "generation")),
	}
	switch kind {
	case nodeproto.PreviewRTCSignalAnswer:
		sig.SDP = "v=0\r\n"
	case nodeproto.PreviewRTCSignalCandidate:
		mid := "0"
		idx := uint16(0)
		sig.Candidate = &nodeproto.PreviewRTCICECandidate{
			Candidate:     "candidate:1 1 udp 2122260223 127.0.0.1 54400 typ host",
			SDPMid:        mid,
			SDPMLineIndex: &idx,
		}
	case nodeproto.PreviewRTCSignalDegrade:
		sig.Degrade = &nodeproto.PreviewRTCDegrade{
			Reason: rapid.SampledFrom([]nodeproto.PreviewRTCDegradeReason{
				nodeproto.PreviewRTCDegradeCapabilityAbsent,
				nodeproto.PreviewRTCDegradeICETimeout,
				nodeproto.PreviewRTCDegradeError,
				nodeproto.PreviewRTCDegradeUnsupported,
			}).Draw(rt, "degrade_reason"),
		}
	}
	return sig
}

func TestRapidRTCServiceSignalOrderingMatchesOracle(t *testing.T) {
	sessions := []string{"s1", "s2"}
	tabs := []string{"tab-1", "tab-2"}
	keys := []rtcPeerKey{
		{session: "s1", tab: "tab-1"}, {session: "s1", tab: "tab-2"},
		{session: "s2", tab: "tab-1"}, {session: "s2", tab: "tab-2"},
	}
	rapid.Check(t, func(rt *rapid.T) {
		stream := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) nodeproto.PreviewRTCSignal {
			return drawRapidRTCSignal(rt, sessions, tabs)
		}), 1, 24).Draw(rt, "signals")

		bridge := newRTCTestBridge(keys...)
		svc := newRTCTestService(bridge)
		svc.rtcTimeout = time.Hour
		defer svc.EndAll()
		oracle := newRapidRTCSignalReference()
		ctx := context.Background()

		for i, sig := range stream {
			res, err := svc.Signal(ctx, sig)
			wantAccepted, wantState, wantReason, wantEpoch, wantGeneration := oracle.apply(sig)
			if err != nil {
				rt.Fatalf("step %d: signal %+v failed: %v", i, sig, err)
			}
			if !res.OK || res.Accepted != wantAccepted || string(res.State) != wantState ||
				res.Epoch != wantEpoch || res.Generation != wantGeneration {
				rt.Fatalf("step %d: signal %+v result %+v, oracle accepted=%v state=%s reason=%q epoch=%d generation=%d",
					i, sig, res, wantAccepted, wantState, wantReason, wantEpoch, wantGeneration)
			}
			if wantState == "degraded_cdp" {
				if string(res.Fallback) != wantReason || res.Transport != nodeproto.PreviewRTCTransportCDP {
					rt.Fatalf("step %d: degraded result %+v, oracle reason %q", i, res, wantReason)
				}
			} else if res.Fallback != "" {
				rt.Fatalf("step %d: non-degraded result has fallback %q: %+v", i, res.Fallback, res)
			}
			if res.AnswerSDP != "" || len(res.Candidates) != 0 {
				rt.Fatalf("step %d: answer/candidate payload without offer: %+v", i, res)
			}
		}
		svc.EndAll()
		if svc.rtcManager().peerCount() != 0 || bridge.boundCount() != 0 {
			rt.Fatalf("EndAll left peers=%d bound=%d", svc.rtcManager().peerCount(), bridge.boundCount())
		}
	})
}

type rapidRTCConcurrentAction struct {
	kind       int
	session    string
	tab        string
	epoch      uint64
	generation uint64
	reason     nodeproto.PreviewRTCDegradeReason
}

func drawRapidRTCConcurrentAction(rt *rapid.T) rapidRTCConcurrentAction {
	return rapidRTCConcurrentAction{
		kind:       rapid.IntRange(0, 5).Draw(rt, "kind"),
		session:    rapid.SampledFrom([]string{"s1", "s2"}).Draw(rt, "session"),
		tab:        rapid.SampledFrom([]string{"tab-1", "tab-2"}).Draw(rt, "tab"),
		epoch:      uint64(rapid.IntRange(1, 6).Draw(rt, "epoch")),
		generation: uint64(rapid.IntRange(1, 6).Draw(rt, "generation")),
		reason: rapid.SampledFrom([]nodeproto.PreviewRTCDegradeReason{
			nodeproto.PreviewRTCDegradeError,
			nodeproto.PreviewRTCDegradeUnsupported,
			nodeproto.PreviewRTCDegradeCapabilityAbsent,
		}).Draw(rt, "reason"),
	}
}

func rapidRTCSignalForAction(a rapidRTCConcurrentAction) nodeproto.PreviewRTCSignal {
	sig := nodeproto.PreviewRTCSignal{
		Version:    nodeproto.PreviewRTCSignalVersion,
		Session:    nodeproto.PreviewSessionID(a.session),
		Tab:        nodeproto.PreviewTabID(a.tab),
		Epoch:      a.epoch,
		Generation: a.generation,
	}
	switch a.kind {
	case 0:
		sig.Kind = nodeproto.PreviewRTCSignalAnswer
		sig.SDP = "v=0\r\n"
	case 1:
		sig.Kind = nodeproto.PreviewRTCSignalCandidate
		mid := "0"
		idx := uint16(0)
		sig.Candidate = &nodeproto.PreviewRTCICECandidate{
			Candidate:     "candidate:1 1 udp 2122260223 127.0.0.1 54400 typ host",
			SDPMid:        mid,
			SDPMLineIndex: &idx,
		}
	case 2:
		sig.Kind = nodeproto.PreviewRTCSignalOffer
		sig.SDP = "v=0\r\n"
	case 3:
		sig.Kind = nodeproto.PreviewRTCSignalDegrade
		sig.Degrade = &nodeproto.PreviewRTCDegrade{Reason: a.reason}
	}
	return sig
}

func TestRapidRTCConcurrentSignalEndAllTabCloseNoDeadlock(t *testing.T) {
	keys := []rtcPeerKey{
		{session: "s1", tab: "tab-1"}, {session: "s1", tab: "tab-2"},
		{session: "s2", tab: "tab-1"}, {session: "s2", tab: "tab-2"},
	}
	rapid.Check(t, func(rt *rapid.T) {
		workers := rapid.IntRange(2, 8).Draw(rt, "workers")
		scripts := make([][]rapidRTCConcurrentAction, workers)
		for w := 0; w < workers; w++ {
			scripts[w] = rapid.SliceOfN(rapid.Custom(drawRapidRTCConcurrentAction), 1, 12).Draw(rt, fmt.Sprintf("script_%d", w))
		}
		closeTab := rapid.Bool().Draw(rt, "close_tab")

		bridge := newRTCTestBridge(keys...)
		svc := newRTCTestService(bridge)
		svc.rtcTimeout = time.Hour
		svc.rtcNewAPI = func() (*webrtc.API, error) {
			return nil, errors.New("test: live peer connections are disabled for this property")
		}
		defer svc.EndAll()

		start := make(chan struct{})
		problems := make(chan string, workers*32)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			actions := scripts[w]
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for _, a := range actions {
					switch a.kind {
					case 4:
						svc.ClosePreviewRTC(nodeproto.PreviewSessionID(a.session), nodeproto.PreviewTabID(a.tab))
					case 5:
						svc.EndPreviewRTC()
					default:
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						res, err := svc.Signal(ctx, rapidRTCSignalForAction(a))
						cancel()
						if err != nil {
							var re *rpc.Error
							if errors.As(err, &re) {
								switch re.Code {
								case "unavailable", "not_found", "resource_exhausted", "browser_failed":
									continue
								}
							}
							problems <- fmt.Sprintf("signal %+v failed with unexpected error %v", a, err)
							continue
						}
						if !res.OK {
							problems <- fmt.Sprintf("signal %+v returned ok=false", a)
						}
					}
				}
			}()
		}
		if closeTab {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				bridge.closeTab("s1", "tab-1")
				bridge.closeTab("s2", "tab-2")
			}()
		}
		close(start)
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			rt.Fatal("concurrent signaling, tab close and EndAll deadlocked")
		}
		close(problems)
		for p := range problems {
			rt.Fatal(p)
		}
		svc.EndAll()
		if got := svc.rtcManager().peerCount(); got != 0 {
			rt.Fatalf("peers left after EndAll: %d", got)
		}
		if got := bridge.boundCount(); got != 0 {
			rt.Fatalf("bound closers left after EndAll: %d", got)
		}
	})
}
