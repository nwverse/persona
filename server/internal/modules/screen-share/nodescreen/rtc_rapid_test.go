package nodescreen

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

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
	sessions map[string]rapidRTCSessionCounters
	peers    map[rtcPeerKey]*rapidRTCPeerReference
}

func newRapidRTCSignalReference() *rapidRTCSignalReference {
	return &rapidRTCSignalReference{
		sessions: map[string]rapidRTCSessionCounters{},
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
				switch sig.Degrade.Reason {
				case "capability_absent", "ice_timeout", "error", "unsupported":
					reason = sig.Degrade.Reason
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
		Session:    rapid.SampledFrom(sessions).Draw(rt, "session"),
		Tab:        rapid.SampledFrom(tabs).Draw(rt, "tab"),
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
			Reason: rapid.SampledFrom([]string{
				nodeproto.PreviewRTCFallbackCapabilityAbsent,
				nodeproto.PreviewRTCFallbackICETimeout,
				nodeproto.PreviewRTCFallbackError,
				nodeproto.PreviewRTCFallbackUnsupported,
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
				if res.Fallback != wantReason || res.Transport != nodeproto.PreviewRTCTransportCDP {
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
	reason     string
}

func drawRapidRTCConcurrentAction(rt *rapid.T) rapidRTCConcurrentAction {
	return rapidRTCConcurrentAction{
		kind:       rapid.IntRange(0, 5).Draw(rt, "kind"),
		session:    rapid.SampledFrom([]string{"s1", "s2"}).Draw(rt, "session"),
		tab:        rapid.SampledFrom([]string{"tab-1", "tab-2"}).Draw(rt, "tab"),
		epoch:      uint64(rapid.IntRange(1, 6).Draw(rt, "epoch")),
		generation: uint64(rapid.IntRange(1, 6).Draw(rt, "generation")),
		reason: rapid.SampledFrom([]string{
			nodeproto.PreviewRTCFallbackError,
			nodeproto.PreviewRTCFallbackUnsupported,
			nodeproto.PreviewRTCFallbackCapabilityAbsent,
		}).Draw(rt, "reason"),
	}
}

func rapidRTCSignalForAction(a rapidRTCConcurrentAction) nodeproto.PreviewRTCSignal {
	sig := nodeproto.PreviewRTCSignal{
		Version:    nodeproto.PreviewRTCSignalVersion,
		Session:    a.session,
		Tab:        a.tab,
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
						svc.ClosePreviewRTC(a.session, a.tab)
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
