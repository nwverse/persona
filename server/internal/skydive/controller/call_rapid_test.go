package controller

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

// TestRapidReconcileLatchesAndLeaseMonotonicity drives random authoritative state snapshots through Reconcile and
// checks safety invariants against an independent oracle after every step: an emergency stop or human preemption
// latch clears queued video, revokes an active lease and fires the matching interruption hook exactly on the
// transition; a latched call stays latched until a strictly newer generation with a non-decreasing human epoch
// arrives; stale snapshots never regress generation, human epoch, lease epoch or approval revision; and an unchanged
// autopilot adopts newer lease bindings without regressing on stale lower values.
func TestRapidReconcileLatchesAndLeaseMonotonicity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var hooks []skydive.InterruptKind
		limits := skydive.VideoLimits{MaxWidth: 100, MaxHeight: 100, MaxBytes: 64, MaxFPS: 1000, MinFPS: 1, Queue: 4}
		lease := rapid.Int64Range(1, 5).Draw(rt, "initialLease")
		approval := rapid.Int64Range(1, 3).Draw(rt, "initialApproval")
		call := NewCall(callTestCaps(), true, skydive.ModeAutopilot, lease, approval, limits, func(kind skydive.InterruptKind) {
			hooks = append(hooks, kind)
		})
		base := time.Unix(1000, 0)
		maxLeaseSeen := call.Snapshot().LeaseEpoch
		maxApprovalByLease := map[int64]int64{call.Snapshot().LeaseEpoch: call.Snapshot().ApprovalRevision}
		lastGeneration := call.Snapshot().Generation
		lastHumanEpoch := call.Snapshot().HumanEpoch
		latched := func(st skydive.State) bool {
			return st.Mode == skydive.ModeEmergencyStop || st.Phase != skydive.PhaseRunning || st.HumanPreempted
		}
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			// Queue a few frames at one-second spacing so valid submissions are accepted before each reconcile.
			for n := rapid.IntRange(0, 2).Draw(rt, "frames"); n > 0; n-- {
				frame := skydive.ScreenFrame{Data: []byte{byte(i + 1), byte(n)}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: uint64(i*8 + n)}
				_ = call.video.SubmitAt(frame, base.Add(time.Duration(i*8+n)*time.Second))
			}
			prev := call.Snapshot()
			in := skydive.State{
				Mode:             skydive.Mode(rapid.SampledFrom([]string{"copilot", "autopilot", "emergency_stop", "bogus"}).Draw(rt, "mode")),
				Phase:            skydive.Phase(rapid.SampledFrom([]string{"running", "paused", "stopped", "bogus"}).Draw(rt, "phase")),
				LeaseEpoch:       rapid.Int64Range(0, 7).Draw(rt, "lease"),
				ApprovalRevision: rapid.Int64Range(0, 3).Draw(rt, "approval"),
				HumanEpoch:       rapid.Int64Range(0, 9).Draw(rt, "humanEpoch"),
				Generation:       rapid.Int64Range(0, 5).Draw(rt, "generation"),
				HumanPreempted:   rapid.Bool().Draw(rt, "humanPreempted"),
				Reason:           rapid.SampledFrom([]string{"", "owner", "hub stop"}).Draw(rt, "reason"),
			}
			stoppedIn := in.Mode.Valid() && (in.Mode == skydive.ModeEmergencyStop || in.Phase == skydive.PhaseStopped)
			preemptIn := in.Mode.Valid() && !stoppedIn && (in.HumanPreempted || in.Phase == skydive.PhasePaused)
			runningIn := in.Mode.Valid() && !stoppedIn && !preemptIn
			stale := in.Generation < prev.Generation || in.HumanEpoch < prev.HumanEpoch
			prevLatched := latched(prev)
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
			// Safety oracle: a latched call stays latched unless this snapshot is a strictly newer authoritative
			// owner reset with a non-decreasing human epoch, and stale snapshots never change local state.
			if runningIn && (stale || prevLatched && in.Generation <= prev.Generation) {
				if after != prev {
					rt.Fatalf("stale or non-reset snapshot changed latched state: in=%+v before=%+v after=%+v", in, prev, after)
				}
			}
			if !in.Mode.Valid() && after != prev {
				rt.Fatalf("invalid mode snapshot changed state: in=%+v before=%+v after=%+v", in, prev, after)
			}
			if preemptIn && in.HumanEpoch > 0 && in.HumanEpoch < prev.HumanEpoch && after != prev {
				rt.Fatalf("stale preemption snapshot changed state: in=%+v before=%+v after=%+v", in, prev, after)
			}
			if runningIn && !stale && in.Generation > prev.Generation {
				if after.Generation != in.Generation || after.HumanEpoch != in.HumanEpoch || after.Phase != skydive.PhaseRunning ||
					after.HumanPreempted || after.Mode == skydive.ModeEmergencyStop {
					rt.Fatalf("authoritative reset did not clear latch and raise floors: in=%+v before=%+v after=%+v", in, prev, after)
				}
			}
			// Unchanged autopilot must adopt newer lease/approval values and ignore stale lower ones.
			if runningIn && !stale && !prevLatched && in.Generation <= prev.Generation && in.Mode == skydive.ModeAutopilot &&
				prev.Mode == skydive.ModeAutopilot && prev.Phase == skydive.PhaseRunning && !prev.Revoked && in.LeaseEpoch > 0 && in.ApprovalRevision > 0 {
				newer := in.LeaseEpoch > prev.LeaseEpoch || in.LeaseEpoch == prev.LeaseEpoch && in.ApprovalRevision > prev.ApprovalRevision
				if newer {
					if after.Mode != skydive.ModeAutopilot || after.LeaseEpoch != in.LeaseEpoch || after.ApprovalRevision != in.ApprovalRevision {
						rt.Fatalf("newer lease binding was not applied: in=%+v before=%+v after=%+v", in, prev, after)
					}
				} else if after.LeaseEpoch != prev.LeaseEpoch || after.ApprovalRevision != prev.ApprovalRevision {
					rt.Fatalf("stale lease binding regressed state: in=%+v before=%+v after=%+v", in, prev, after)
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
			if (isStopped || isPaused) && call.VideoStats().Queued != 0 {
				rt.Fatalf("latched state kept %d queued frames: %+v", call.VideoStats().Queued, after)
			}
			if after.Generation < lastGeneration {
				rt.Fatalf("generation went backwards: %d < %d", after.Generation, lastGeneration)
			}
			if after.Generation > lastGeneration {
				lastGeneration = after.Generation
			}
			if after.HumanEpoch < lastHumanEpoch {
				rt.Fatalf("human epoch went backwards: %d < %d", after.HumanEpoch, lastHumanEpoch)
			}
			if after.HumanEpoch > lastHumanEpoch {
				lastHumanEpoch = after.HumanEpoch
			}
			if after.LeaseEpoch > 0 {
				if after.LeaseEpoch != prev.LeaseEpoch && after.LeaseEpoch <= maxLeaseSeen {
					rt.Fatalf("old lease epoch %d re-granted (max %d, prev=%+v after=%+v)", after.LeaseEpoch, maxLeaseSeen, prev, after)
				}
				if after.LeaseEpoch > maxLeaseSeen {
					maxLeaseSeen = after.LeaseEpoch
				}
				if after.ApprovalRevision > maxApprovalByLease[after.LeaseEpoch] {
					maxApprovalByLease[after.LeaseEpoch] = after.ApprovalRevision
				} else if after.ApprovalRevision < maxApprovalByLease[after.LeaseEpoch] {
					rt.Fatalf("approval revision went backwards for lease %d: %d < %d (prev=%+v after=%+v)",
						after.LeaseEpoch, after.ApprovalRevision, maxApprovalByLease[after.LeaseEpoch], prev, after)
				}
			}
		}
	})
}
