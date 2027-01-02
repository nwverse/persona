package previeworigin

import (
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"pgregory.net/rapid"
)

func TestRTCFSMTransitions(t *testing.T) {
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	m := NewRTCMachine(RTCOptions{Capable: true, Timeout: 4 * time.Second})
	if m.State() != RTCStateIdle || m.Reason() != "" {
		t.Fatalf("new machine = %s/%q, want idle", m.State(), m.Reason())
	}
	if _, ok := m.Deadline(); ok {
		t.Fatal("idle machine has a deadline")
	}

	// Candidate alone never starts a negotiation.
	if st := m.Candidate(base, 1, 1); !st.Accepted || st.To != RTCStateIdle {
		t.Fatalf("candidate in idle = %+v, want accepted and idle", st)
	}
	if st := m.Offer(base, 1, 2); !st.Accepted || st.To != RTCStateConnecting || st.From != RTCStateIdle {
		t.Fatalf("offer = %+v, want idle -> connecting", st)
	}
	deadline, ok := m.Deadline()
	if !ok || !deadline.Equal(base.Add(4*time.Second)) {
		t.Fatalf("deadline = %v/%v, want %v", deadline, ok, base.Add(4*time.Second))
	}
	if st := m.Answer(base.Add(time.Second), 1, 3); !st.Accepted || st.To != RTCStateConnecting {
		t.Fatalf("answer = %+v, want connecting", st)
	}
	if st := m.Candidate(base.Add(2*time.Second), 1, 4); !st.Accepted || st.To != RTCStateConnecting {
		t.Fatalf("candidate = %+v, want connecting", st)
	}
	// Trickle signals must not extend the bounded connect deadline.
	if d, ok := m.Deadline(); !ok || !d.Equal(deadline) {
		t.Fatalf("deadline after trickle = %v/%v, want unchanged %v", d, ok, deadline)
	}
	if st := m.Connected(base.Add(3*time.Second), 1, 5); !st.Accepted || st.From != RTCStateConnecting || st.To != RTCStateWebRTC {
		t.Fatalf("connected = %+v, want connecting -> webrtc", st)
	}
	if _, ok := m.Deadline(); ok {
		t.Fatal("webrtc machine still has a deadline")
	}
	if st := m.Offer(base.Add(3*time.Second), 1, 6); !st.Accepted || st.To != RTCStateWebRTC {
		t.Fatalf("renegotiation offer = %+v, want accepted and webrtc", st)
	}
	if st := m.Degrade(base.Add(3*time.Second), 1, 7, string(RTCFallbackError)); !st.Accepted || st.From != RTCStateWebRTC || st.To != RTCStateDegradedCDP || st.Reason != string(RTCFallbackError) {
		t.Fatalf("degrade = %+v, want webrtc -> degraded_cdp/error", st)
	}
	// Degraded is terminal for transport: a fresh offer never restores WebRTC.
	if st := m.Offer(base.Add(3*time.Second), 1, 8); !st.Accepted || st.To != RTCStateDegradedCDP || st.Reason != string(RTCFallbackError) {
		t.Fatalf("offer after degrade = %+v, want degraded_cdp kept", st)
	}
	if st := m.Close(); !st.Changed || st.To != RTCStateClosed || st.Reason != RTCCloseReason {
		t.Fatalf("close = %+v, want closed", st)
	}
	if st := m.Close(); st.Changed || st.To != RTCStateClosed {
		t.Fatalf("second close = %+v, want idempotent closed", st)
	}
	if st := m.Offer(base.Add(time.Hour), 9, 99); st.Accepted || st.To != RTCStateClosed {
		t.Fatalf("offer after close = %+v, want rejected closed", st)
	}
}

func TestRTCFSMTimeoutAndExplicitFallbacks(t *testing.T) {
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("bounded ice timeout", func(t *testing.T) {
		m := NewRTCMachine(RTCOptions{Capable: true, Timeout: RTCConnectTimeout})
		if st := m.Offer(base, 1, 1); st.To != RTCStateConnecting {
			t.Fatalf("offer = %+v", st)
		}
		if st := m.Tick(base.Add(RTCConnectTimeout - time.Millisecond)); st.To != RTCStateConnecting {
			t.Fatalf("tick before deadline = %+v, want connecting", st)
		}
		if st := m.Tick(base.Add(RTCConnectTimeout)); st.To != RTCStateDegradedCDP || st.Reason != string(RTCFallbackICETimeout) || st.From != RTCStateConnecting {
			t.Fatalf("tick at deadline = %+v, want connecting -> degraded_cdp/ice_timeout", st)
		}
		if st := m.Connected(base.Add(RTCConnectTimeout), 1, 2); st.To != RTCStateDegradedCDP {
			t.Fatalf("connected after timeout = %+v, want monotonic degraded_cdp", st)
		}
	})

	t.Run("explicit capability and error fallback from idle", func(t *testing.T) {
		for _, reason := range []string{string(RTCFallbackCapabilityAbsent), string(RTCFallbackError), string(RTCFallbackUnsupported)} {
			m := NewRTCMachine(RTCOptions{Capable: true})
			st := m.Degrade(base, 1, 1, reason)
			if st.To != RTCStateDegradedCDP || st.Reason != reason || st.From != RTCStateIdle {
				t.Fatalf("degrade(%q) = %+v", reason, st)
			}
		}
		// An unknown or empty reason normalizes to error instead of leaving a vague state.
		m := NewRTCMachine(RTCOptions{Capable: true})
		if st := m.Degrade(base, 1, 1, "nonsense"); st.To != RTCStateDegradedCDP || st.Reason != string(RTCFallbackError) {
			t.Fatalf("unknown degrade reason = %+v, want error", st)
		}
	})

	t.Run("capability absent starts on cdp", func(t *testing.T) {
		m := NewRTCMachine(RTCOptions{Capable: false})
		if m.State() != RTCStateDegradedCDP || m.Reason() != string(RTCFallbackCapabilityAbsent) {
			t.Fatalf("capability-absent machine = %s/%q, want degraded_cdp/capability_absent", m.State(), m.Reason())
		}
		if st := m.Offer(base, 1, 1); st.To != RTCStateDegradedCDP {
			t.Fatalf("offer without capability = %+v, want degraded_cdp", st)
		}
		if st := m.Close(); st.To != RTCStateClosed {
			t.Fatalf("close = %+v", st)
		}
	})
}

func TestRTCFSMRejectsStaleGenerationAndEpoch(t *testing.T) {
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	m := NewRTCMachine(RTCOptions{Capable: true, Timeout: time.Hour})
	if st := m.Offer(base, 2, 5); !st.Accepted || st.To != RTCStateConnecting {
		t.Fatalf("initial offer = %+v", st)
	}
	for _, tc := range []struct {
		name       string
		epoch, gen uint64
	}{
		{"same pair", 2, 5},
		{"older generation same epoch", 2, 4},
		{"older epoch with higher generation", 1, 99},
		{"zero epoch", 0, 6},
		{"zero generation", 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := m.Snapshot()
			st := m.Answer(base, tc.epoch, tc.gen)
			if st.Accepted || st.Changed {
				t.Fatalf("stale answer accepted: %+v", st)
			}
			after := m.Snapshot()
			if after != before {
				t.Fatalf("stale signal changed state: %+v -> %+v", before, after)
			}
		})
	}
	if st := m.Answer(base, 2, 6); !st.Accepted || m.Generation() != 6 || m.Epoch() != 2 {
		t.Fatalf("fresh generation rejected: %+v", st)
	}
	if st := m.Offer(base, 3, 1); !st.Accepted || m.Epoch() != 3 || m.Generation() != 1 {
		t.Fatalf("fresh epoch rejected: %+v", st)
	}
	if st := m.Offer(base, 2, 50); st.Accepted {
		t.Fatalf("stale epoch accepted after epoch 3: %+v", st)
	}
}

// A random operation sequence never panics, never leaves the closed state set, never lowers the state rank (so
// degradation is monotonic), and always reaches closed on Close with idempotent repeated closes.
func TestRTCFSMNoDeadlockAndMonotonicRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		capable := rapid.Bool().Draw(rt, "capable")
		timeout := time.Duration(rapid.IntRange(1, 2000).Draw(rt, "timeoutMs")) * time.Millisecond
		m := NewRTCMachine(RTCOptions{Capable: capable, Timeout: timeout})
		at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		prevRank := rtcStateRank(m.State())
		if prevRank < 0 {
			rt.Fatalf("initial state %q is not in the closed set", m.State())
		}
		if !capable && (m.State() != RTCStateDegradedCDP || m.Reason() != string(RTCFallbackCapabilityAbsent)) {
			rt.Fatalf("capability-absent start = %s/%q", m.State(), m.Reason())
		}
		steps := rapid.IntRange(1, 60).Draw(rt, "steps")
		ops := []string{"offer", "answer", "candidate", "connected", "degrade", "tick", "close"}
		reasons := []string{string(RTCFallbackCapabilityAbsent), string(RTCFallbackICETimeout), string(RTCFallbackError), string(RTCFallbackUnsupported), "", "bogus"}
		for i := 0; i < steps; i++ {
			at = at.Add(time.Duration(rapid.IntRange(0, 2000).Draw(rt, "dtMs")) * time.Millisecond)
			epoch := rapid.Uint64Range(0, 3).Draw(rt, "epoch")
			gen := rapid.Uint64Range(0, 12).Draw(rt, "generation")
			before := m.Snapshot()
			op := rapid.SampledFrom(ops).Draw(rt, "op")
			switch op {
			case "offer":
				m.Offer(at, epoch, gen)
			case "answer":
				m.Answer(at, epoch, gen)
			case "candidate":
				m.Candidate(at, epoch, gen)
			case "connected":
				m.Connected(at, epoch, gen)
			case "degrade":
				m.Degrade(at, epoch, gen, rapid.SampledFrom(reasons).Draw(rt, "reason"))
			case "tick":
				m.Tick(at)
			case "close":
				m.Close()
			}
			after := m.Snapshot()
			rank := rtcStateRank(after.State)
			if rank < 0 {
				rt.Fatalf("step %d (%s): state %q left the closed set", i, op, after.State)
			}
			if rank < prevRank {
				rt.Fatalf("step %d (%s): state rank fell %d -> %d (%s -> %s)", i, op, prevRank, rank, before.State, after.State)
			}
			if before.State == RTCStateDegradedCDP && after.State != RTCStateDegradedCDP && after.State != RTCStateClosed {
				rt.Fatalf("step %d (%s): degraded_cdp moved back to %s", i, op, after.State)
			}
			if before.State == RTCStateClosed && after.State != RTCStateClosed {
				rt.Fatalf("step %d (%s): closed moved to %s", i, op, after.State)
			}
			if after.State == RTCStateDegradedCDP && after.Reason == "" {
				rt.Fatalf("step %d (%s): degraded_cdp has no reason", i, op)
			}
			prevRank = rank
		}
		if st := m.Close(); m.State() != RTCStateClosed || st.To != RTCStateClosed {
			rt.Fatalf("close did not reach closed: %+v", st)
		}
		if st := m.Close(); st.Changed || m.State() != RTCStateClosed {
			rt.Fatalf("second close was not idempotent: %+v", st)
		}
		if st := m.Offer(at.Add(time.Hour), 9, 99); st.Accepted || m.State() != RTCStateClosed {
			rt.Fatalf("event after close was accepted: %+v", st)
		}
	})
}

// The connect timeout is bounded: once an offer starts connecting, observing a time at or after the deadline always
// falls back to degraded_cdp with ice_timeout, and trickle candidates in between never extend that deadline.
func TestRTCFSMTimeoutBoundedRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		timeout := time.Duration(rapid.IntRange(2, 5000).Draw(rt, "timeoutMs")) * time.Millisecond
		start := time.Unix(int64(rapid.IntRange(0, 1_000_000).Draw(rt, "startSec")), 0).UTC()
		epoch := rapid.Uint64Range(1, 5).Draw(rt, "epoch")
		generation := rapid.Uint64Range(1, 5).Draw(rt, "generation")
		m := NewRTCMachine(RTCOptions{Capable: true, Timeout: timeout})
		if st := m.Offer(start, epoch, generation); !st.Accepted || st.To != RTCStateConnecting {
			rt.Fatalf("offer = %+v, want connecting", st)
		}
		deadline, ok := m.Deadline()
		if !ok || !deadline.Equal(start.Add(timeout)) {
			rt.Fatalf("deadline = %v/%v, want %v", deadline, ok, start.Add(timeout))
		}
		mid := start.Add(timeout / 2)
		if st := m.Candidate(mid, epoch, generation+1); !st.Accepted || st.To != RTCStateConnecting {
			rt.Fatalf("candidate before deadline = %+v", st)
		}
		if d, ok := m.Deadline(); !ok || !d.Equal(deadline) {
			rt.Fatalf("deadline changed after candidate: %v/%v, want %v", d, ok, deadline)
		}
		if st := m.Tick(start.Add(timeout - time.Nanosecond)); st.To != RTCStateConnecting {
			rt.Fatalf("tick just before deadline = %+v, want connecting", st)
		}
		if st := m.Tick(start.Add(timeout)); st.From != RTCStateConnecting || st.To != RTCStateDegradedCDP || st.Reason != string(RTCFallbackICETimeout) {
			rt.Fatalf("tick at deadline = %+v, want degraded_cdp/ice_timeout", st)
		}
		if st := m.Offer(start.Add(timeout+time.Second), epoch+1, generation); st.To != RTCStateDegradedCDP {
			rt.Fatalf("offer after timeout = %+v, want degraded_cdp kept", st)
		}
	})
}

// Any signal whose (epoch, generation) pair is not strictly newer than the last accepted pair is rejected without
// changing the state or the recorded pair.
func TestRTCFSMStaleGenerationRejectedRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := NewRTCMachine(RTCOptions{Capable: true, Timeout: time.Hour})
		at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		var lastEpoch, lastGeneration uint64
		steps := rapid.IntRange(1, 80).Draw(rt, "steps")
		kinds := []string{"offer", "answer", "candidate", "connected", "degrade"}
		for i := 0; i < steps; i++ {
			epoch := rapid.Uint64Range(0, 4).Draw(rt, "epoch")
			generation := rapid.Uint64Range(0, 10).Draw(rt, "generation")
			// Independent lexicographic model of the freshness contract, not the production predicate: both
			// counters must be positive and the (epoch, generation) pair must be strictly newer.
			fresh := epoch > 0 && generation > 0 &&
				(epoch > lastEpoch || (epoch == lastEpoch && generation > lastGeneration))
			before := m.Snapshot()
			kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
			var st RTCStep
			switch kind {
			case "offer":
				st = m.Offer(at, epoch, generation)
			case "answer":
				st = m.Answer(at, epoch, generation)
			case "candidate":
				st = m.Candidate(at, epoch, generation)
			case "connected":
				st = m.Connected(at, epoch, generation)
			case "degrade":
				st = m.Degrade(at, epoch, generation, string(RTCFallbackError))
			}
			if st.Accepted != fresh {
				rt.Fatalf("step %d (%s epoch=%d generation=%d): Accepted=%v, want %v (last %d/%d)",
					i, kind, epoch, generation, st.Accepted, fresh, lastEpoch, lastGeneration)
			}
			after := m.Snapshot()
			if !fresh {
				if after.State != before.State || after.Epoch != before.Epoch || after.Generation != before.Generation {
					rt.Fatalf("step %d: stale %s changed state %+v -> %+v", i, kind, before, after)
				}
				continue
			}
			lastEpoch, lastGeneration = epoch, generation
			if after.Epoch != lastEpoch || after.Generation != lastGeneration {
				rt.Fatalf("step %d: accepted pair recorded as %d/%d, want %d/%d", i, after.Epoch, after.Generation, lastEpoch, lastGeneration)
			}
			if rtcStateRank(after.State) < rtcStateRank(before.State) {
				rt.Fatalf("step %d: accepted %s lowered state %s -> %s", i, kind, before.State, after.State)
			}
		}
	})
}

// Capability negotiation is additive in both directions: a node without PreviewWebRTCV1 (or an old hub) stays on
// CDP without errors and can never enter connecting/webrtc, and a capability-absent machine stays degraded.
func TestRTCFSMCapabilityAbsentFallsBackToCDPRapid(t *testing.T) {
	baseCaps := []string{nodeproto.Sessions, nodeproto.Preview, nodeproto.PreviewURL, "custom_cap"}
	rapid.Check(t, func(rt *rapid.T) {
		var caps []string
		for i, c := range baseCaps {
			if rapid.Bool().Draw(rt, "cap"+strconv.Itoa(i)) {
				caps = append(caps, c)
			}
		}
		// New hub + old node: CDP fallback with capability_absent, signaling never routed.
		d := NegotiateRTCTransport(true, caps)
		if d.Transport != RTCTransportCDP || string(d.Fallback) != string(RTCFallbackCapabilityAbsent) || d.Routed {
			rt.Fatalf("old node negotiation = %+v, want cdp/capability_absent", d)
		}
		// Old hub + new node: no signaling route, stays on CDP.
		withRTC := append(append([]string{}, caps...), nodeproto.PreviewWebRTCV1)
		dOld := NegotiateRTCTransport(false, withRTC)
		if dOld.Transport != RTCTransportCDP || string(dOld.Fallback) != string(RTCFallbackHubLegacy) || dOld.Routed {
			rt.Fatalf("old hub negotiation = %+v, want cdp/hub_legacy", dOld)
		}
		// New hub + new node: WebRTC signaling is routed.
		dNew := NegotiateRTCTransport(true, withRTC)
		if dNew.Transport != RTCTransportWebRTC || !dNew.Routed || dNew.Fallback != "" {
			rt.Fatalf("new pair negotiation = %+v, want webrtc routed", dNew)
		}

		m := NewRTCMachine(RTCOptions{Capable: false, Timeout: time.Second})
		if m.State() != RTCStateDegradedCDP || m.Reason() != string(RTCFallbackCapabilityAbsent) {
			rt.Fatalf("capability-absent start = %s/%q", m.State(), m.Reason())
		}
		at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			at = at.Add(time.Duration(rapid.IntRange(0, 1000).Draw(rt, "dtMs")) * time.Millisecond)
			epoch := rapid.Uint64Range(1, 3).Draw(rt, "epoch")
			gen := rapid.Uint64Range(1, 8).Draw(rt, "generation")
			switch rapid.IntRange(0, 5).Draw(rt, "op") {
			case 0:
				m.Offer(at, epoch, gen)
			case 1:
				m.Answer(at, epoch, gen)
			case 2:
				m.Candidate(at, epoch, gen)
			case 3:
				m.Connected(at, epoch, gen)
			case 4:
				m.Tick(at)
			case 5:
				if rapid.Bool().Draw(rt, "close") {
					m.Close()
				}
			}
			state := m.State()
			if state != RTCStateDegradedCDP && state != RTCStateClosed {
				rt.Fatalf("capability-absent machine entered %s", state)
			}
		}
	})
}

// Concurrent operations from many goroutines never deadlock or race (run with -race) and Close always terminates
// the machine.
func TestRTCFSMConcurrentNoDeadlock(t *testing.T) {
	const workers = 16
	const iterations = 400
	m := NewRTCMachine(RTCOptions{Capable: true, Timeout: 5 * time.Millisecond})
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	start := make(chan struct{})
	done := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			x := uint64(id + 1)
			for i := 0; i < iterations; i++ {
				x = x*6364136223846793005 + 1442695040888963407
				epoch := uint64(1 + (x>>33)%3)
				gen := uint64(1 + i%50)
				at := base.Add(time.Duration(i%10) * time.Millisecond)
				switch x % 7 {
				case 0:
					m.Offer(at, epoch, gen)
				case 1:
					m.Answer(at, epoch, gen)
				case 2:
					m.Candidate(at, epoch, gen)
				case 3:
					m.Connected(at, epoch, gen)
				case 4:
					m.Degrade(at, epoch, gen, string(RTCFallbackError))
				case 5:
					m.Tick(at)
				case 6:
					m.Snapshot()
				}
			}
			m.Close()
		}(w)
	}
	go func() {
		close(start)
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RTC machine operations deadlocked")
	}
	if m.State() != RTCStateClosed || m.Reason() != RTCCloseReason {
		t.Fatalf("final state = %s/%q, want closed", m.State(), m.Reason())
	}
	if rank := rtcStateRank(m.State()); rank != 4 {
		t.Fatalf("closed rank = %v", rank)
	}
}

func ExampleRTCSignal() {
	sig := RTCSignal{
		Version: RTCSignalVersion, Kind: RTCSignalOffer, Session: "v1", Tab: "tab-1",
		Epoch: 1, Generation: 1, SDP: "v=0\r\n",
	}
	if err := ValidateRTCSignal(sig); err != nil {
		panic(err)
	}
	fmt.Println(sig.Kind, sig.Session, sig.Tab)
	// Output: offer v1 tab-1
}
