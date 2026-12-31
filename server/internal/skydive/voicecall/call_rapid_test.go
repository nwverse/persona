package voicecall

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/skydive"
	"github.com/nwverse/persona/server/internal/skydive/voicewire"
)

// TestRapidReconcileLatchesAndLeaseMonotonicity drives random authoritative state snapshots through Reconcile and
// checks the safety invariants after every step: an emergency stop or human preemption latch clears queued video,
// revokes an active lease and fires the matching interruption hook exactly on the transition; a latched state keeps
// its queue empty; and a non-zero lease epoch never goes backwards, with no re-grant of an old epoch after reset.
func TestRapidReconcileLatchesAndLeaseMonotonicity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var hooks []skydive.InterruptKind
		limits := skydive.VideoLimits{MaxWidth: 100, MaxHeight: 100, MaxBytes: 64, MaxFPS: 1000, MinFPS: 1, Queue: 4}
		lease := rapid.Int64Range(1, 5).Draw(rt, "initialLease")
		approval := rapid.Int64Range(1, 3).Draw(rt, "initialApproval")
		call := NewCall(voicewire.FakeCapabilities(), true, skydive.ModeAutopilot, lease, approval, limits, func(kind skydive.InterruptKind) {
			hooks = append(hooks, kind)
		})
		base := time.Unix(1000, 0)
		var maxLeaseSeen int64
		lastGeneration := call.Snapshot().Generation
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			// Queue a few frames at one-second spacing so valid submissions are accepted before each reconcile.
			for n := rapid.IntRange(0, 2).Draw(rt, "frames"); n > 0; n-- {
				frame := skydive.ScreenFrame{Data: []byte{byte(i + 1), byte(n)}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: uint64(i*8 + n)}
				_ = call.video.submitAt(frame, base.Add(time.Duration(i*8+n)*time.Second))
			}
			prev := call.Snapshot()
			in := skydive.State{
				Mode:             skydive.Mode(rapid.SampledFrom([]string{"copilot", "autopilot", "emergency_stop", "bogus"}).Draw(rt, "mode")),
				Phase:            skydive.Phase(rapid.SampledFrom([]string{"running", "paused", "stopped", "bogus"}).Draw(rt, "phase")),
				LeaseEpoch:       rapid.Int64Range(0, 7).Draw(rt, "lease"),
				ApprovalRevision: rapid.Int64Range(0, 3).Draw(rt, "approval"),
				HumanEpoch:       rapid.Int64Range(0, 9).Draw(rt, "humanEpoch"),
				HumanPreempted:   rapid.Bool().Draw(rt, "humanPreempted"),
				Reason:           rapid.SampledFrom([]string{"", "owner", "hub stop"}).Draw(rt, "reason"),
			}
			beforeHooks := len(hooks)
			call.Reconcile(in)
			after := call.Snapshot()
			wasStopped := prev.Mode == skydive.ModeEmergencyStop || prev.Phase == skydive.PhaseStopped
			wasPaused := !wasStopped && (prev.HumanPreempted || prev.Phase == skydive.PhasePaused)
			isStopped := after.Mode == skydive.ModeEmergencyStop || after.Phase == skydive.PhaseStopped
			isPaused := !isStopped && (after.HumanPreempted || after.Phase == skydive.PhasePaused)
			newHooks := hooks[beforeHooks:]
			switch {
			case isStopped && !wasStopped:
				if len(newHooks) != 1 || newHooks[0] != skydive.InterruptEmergencyStop {
					rt.Fatalf("stop transition hooks = %v (in=%+v before=%+v after=%+v)", newHooks, in, prev, after)
				}
			case isPaused && !wasPaused:
				if len(newHooks) != 1 || newHooks[0] != skydive.InterruptHumanPreempt {
					rt.Fatalf("preemption transition hooks = %v (in=%+v before=%+v after=%+v)", newHooks, in, prev, after)
				}
			default:
				if len(newHooks) != 0 {
					rt.Fatalf("unexpected hook %v on in=%+v before=%+v after=%+v", newHooks, in, prev, after)
				}
			}
			if isStopped {
				if after.Mode != skydive.ModeEmergencyStop || after.Phase != skydive.PhaseStopped {
					rt.Fatalf("stopped state split: %+v", after)
				}
				if after.LeaseEpoch > 0 && !after.Revoked {
					rt.Fatalf("stopped state kept an unrevoked lease: %+v", after)
				}
			}
			if isPaused {
				if after.Mode != skydive.ModeCopilot || after.Phase != skydive.PhasePaused || !after.HumanPreempted {
					rt.Fatalf("preempted state = %+v", after)
				}
				if after.LeaseEpoch > 0 && !after.Revoked {
					rt.Fatalf("preempted state kept an unrevoked lease: %+v", after)
				}
			}
			if isStopped || isPaused {
				if q := call.VideoStats().Queued; q != 0 {
					rt.Fatalf("latched state kept %d queued frames: %+v", q, after)
				}
			}
			if after.Generation < lastGeneration {
				rt.Fatalf("generation went backwards: %d < %d", after.Generation, lastGeneration)
			}
			if after.Generation > lastGeneration {
				lastGeneration = after.Generation
			}
			if after.LeaseEpoch > 0 {
				if after.LeaseEpoch != prev.LeaseEpoch && after.LeaseEpoch <= maxLeaseSeen {
					rt.Fatalf("old lease epoch %d re-granted (max %d, prev=%+v after=%+v)", after.LeaseEpoch, maxLeaseSeen, prev, after)
				}
				if after.LeaseEpoch > maxLeaseSeen {
					maxLeaseSeen = after.LeaseEpoch
				}
			}
		}
	})
}
