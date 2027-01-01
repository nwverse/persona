package controller

import (
	"errors"
	"testing"
	"time"

	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

func callTestCaps() skydive.Capabilities {
	return skydive.Capabilities{Provider: skydive.ProviderFake, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

func TestCallReconcileFiresInterruptionHookAndClearsVideo(t *testing.T) {
	var kinds []skydive.InterruptKind
	limits := skydive.VideoLimits{MaxWidth: 100, MaxHeight: 100, MaxBytes: 64, MaxFPS: 1000, MinFPS: 1, Queue: 4}
	call := NewCall(callTestCaps(), true, skydive.ModeAutopilot, 5, 2, limits, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	base := time.Unix(1000, 0)
	for i := 0; i < 3; i++ {
		frame := skydive.ScreenFrame{Data: []byte{byte(i + 1)}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: uint64(i + 1)}
		res := call.video.SubmitAt(frame, base.Add(time.Duration(i)*time.Second))
		if res.Status != skydive.VideoAccepted {
			t.Fatalf("submit %d = %+v", i, res)
		}
	}
	if got := call.VideoStats().Queued; got != 3 {
		t.Fatalf("queued = %d, want 3", got)
	}
	call.Reconcile(skydive.State{Mode: skydive.ModeEmergencyStop, Phase: skydive.PhaseStopped, Reason: "external"})
	if len(kinds) != 1 || kinds[0] != skydive.InterruptEmergencyStop {
		t.Fatalf("hook kinds after stop = %v", kinds)
	}
	if got := call.VideoStats().Queued; got != 0 {
		t.Fatalf("queued after stop = %d, want 0", got)
	}
	if st := call.Snapshot(); st.Mode != skydive.ModeEmergencyStop || st.Phase != skydive.PhaseStopped {
		t.Fatalf("state after stop = %+v", st)
	}

	// A fresh autopilot call downgrades immediately to paused Co-pilot on human preemption.
	kinds = nil
	preempt := NewCall(callTestCaps(), true, skydive.ModeAutopilot, 6, 2, limits, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	for i := 0; i < 2; i++ {
		frame := skydive.ScreenFrame{Data: []byte{byte(i + 1)}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: uint64(i + 1)}
		if res := preempt.video.SubmitAt(frame, base.Add(time.Duration(i)*time.Second)); res.Status != skydive.VideoAccepted {
			t.Fatalf("submit %d = %+v", i, res)
		}
	}
	preempt.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhasePaused, HumanPreempted: true, HumanEpoch: 9})
	if len(kinds) != 1 || kinds[0] != skydive.InterruptHumanPreempt {
		t.Fatalf("hook kinds after preemption = %v", kinds)
	}
	if got := preempt.VideoStats().Queued; got != 0 {
		t.Fatalf("queued after preemption = %d, want 0", got)
	}
	st := preempt.Snapshot()
	if st.Mode != skydive.ModeCopilot || st.Phase != skydive.PhasePaused || !st.HumanPreempted || !st.Revoked || st.HumanEpoch != 9 {
		t.Fatalf("state after preemption = %+v", st)
	}
}

func TestCallReconcileModeChangeUpdatesController(t *testing.T) {
	var kinds []skydive.InterruptKind
	call := NewCall(callTestCaps(), false, skydive.ModeAutopilot, 5, 2, skydive.VideoLimits{}, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	call.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhaseRunning})
	if st := call.Snapshot(); st.Mode != skydive.ModeCopilot || st.Phase != skydive.PhaseRunning {
		t.Fatalf("state after mode change = %+v", st)
	}
	if len(kinds) != 0 {
		t.Fatalf("mode change unexpectedly fired interruption hook: %v", kinds)
	}
	// A hub owner reset clears a local latch and returns to running co-pilot.
	call.Reconcile(skydive.State{Mode: skydive.ModeEmergencyStop, Phase: skydive.PhaseStopped, Reason: "stop"})
	if st := call.Snapshot(); st.Mode != skydive.ModeEmergencyStop {
		t.Fatalf("state after stop = %+v", st)
	}
	call.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhaseRunning, Generation: 1})
	if st := call.Snapshot(); st.Mode != skydive.ModeCopilot || st.Phase != skydive.PhaseRunning || st.Generation != 1 {
		t.Fatalf("state after reset = %+v", st)
	}
}

func TestCallSetModeEmergencyStopAndStoppedReconcileClearVideo(t *testing.T) {
	var kinds []skydive.InterruptKind
	limits := skydive.VideoLimits{MaxWidth: 100, MaxHeight: 100, MaxBytes: 64, MaxFPS: 1000, MinFPS: 1, Queue: 4}
	call := NewCall(callTestCaps(), true, skydive.ModeAutopilot, 5, 2, limits, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	base := time.Unix(1000, 0)
	for i := 0; i < 2; i++ {
		frame := skydive.ScreenFrame{Data: []byte{byte(i + 1)}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: uint64(i + 1)}
		if res := call.video.SubmitAt(frame, base.Add(time.Duration(i)*time.Second)); res.Status != skydive.VideoAccepted {
			t.Fatalf("submit %d = %+v", i, res)
		}
	}
	if _, err := call.SetMode(skydive.ModeEmergencyStop, 0, 0); err != nil {
		t.Fatalf("SetMode emergency_stop: %v", err)
	}
	if q := call.VideoStats().Queued; q != 0 {
		t.Fatalf("SetMode emergency_stop left %d queued frames", q)
	}
	if len(kinds) != 1 || kinds[0] != skydive.InterruptEmergencyStop {
		t.Fatalf("SetMode emergency_stop hooks = %v", kinds)
	}
	for i := 0; i < 2; i++ {
		frame := skydive.ScreenFrame{Data: []byte{byte(i + 3)}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: uint64(i + 3)}
		if res := call.video.SubmitAt(frame, base.Add(time.Duration(i+3)*time.Second)); res.Status != skydive.VideoAccepted {
			t.Fatalf("resubmit %d = %+v", i, res)
		}
	}
	if q := call.VideoStats().Queued; q != 2 {
		t.Fatalf("resubmitted queued = %d, want 2", q)
	}
	// Reconcile of an already stopped state takes the early return and still clears queued frames without refiring.
	call.Reconcile(skydive.State{Mode: skydive.ModeEmergencyStop, Phase: skydive.PhaseStopped})
	if q := call.VideoStats().Queued; q != 0 {
		t.Fatalf("stopped early-return Reconcile left %d queued frames", q)
	}
	if len(kinds) != 1 {
		t.Fatalf("repeated stop refired hooks: %v", kinds)
	}
	// Invalid mode and calls already stopped clear queued frames as well.
	stopped := NewCall(callTestCaps(), true, skydive.ModeEmergencyStop, 0, 0, limits, nil)
	stopped.ClearVideo()
	call.Reconcile(skydive.State{Mode: skydive.ModeEmergencyStop, Phase: skydive.PhaseStopped, Reason: "stop"})
	if _, err := call.SetMode(skydive.Mode("bogus"), 0, 0); err == nil {
		t.Fatal("invalid mode must fail")
	}
	if _, ok := call.PopVideo(); ok {
		t.Fatal("latched call drained a queued frame")
	}
}

func TestCallReconcileKeepsLatchesAgainstStaleSnapshots(t *testing.T) {
	var kinds []skydive.InterruptKind
	limits := skydive.VideoLimits{MaxWidth: 100, MaxHeight: 100, MaxBytes: 64, MaxFPS: 1000, MinFPS: 1, Queue: 4}
	call := NewCall(callTestCaps(), true, skydive.ModeAutopilot, 5, 2, limits, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	call.EmergencyStop("local stop")
	kinds = nil
	call.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 5, ApprovalRevision: 2})
	if st := call.Snapshot(); st.Mode != skydive.ModeEmergencyStop || st.Phase != skydive.PhaseStopped || !st.Revoked {
		t.Fatalf("stale running snapshot cleared local stop latch: %+v", st)
	}
	if len(kinds) != 0 {
		t.Fatalf("stale running snapshot fired hooks: %v", kinds)
	}

	preempt := NewCall(callTestCaps(), true, skydive.ModeAutopilot, 5, 2, limits, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	preempt.HumanPreempted(9)
	kinds = nil
	// Stale running snapshots at the same generation or a lower human epoch never clear the preemption latch.
	for _, st := range []skydive.State{
		{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 5, ApprovalRevision: 2, Generation: 0, HumanEpoch: 9},
		{Mode: skydive.ModeCopilot, Phase: skydive.PhaseRunning, Generation: 1, HumanEpoch: 8},
	} {
		preempt.Reconcile(st)
		if got := preempt.Snapshot(); got.Mode != skydive.ModeCopilot || got.Phase != skydive.PhasePaused || !got.HumanPreempted || got.HumanEpoch != 9 {
			t.Fatalf("stale snapshot %+v cleared latch: %+v", st, got)
		}
		if len(kinds) != 0 {
			t.Fatalf("stale snapshot %+v fired hooks: %v", st, kinds)
		}
	}
	// An authoritative owner reset at a strictly newer generation clears the latch and raises the local floors.
	preempt.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhaseRunning, Generation: 2, HumanEpoch: 9})
	if got := preempt.Snapshot(); got.Mode != skydive.ModeCopilot || got.Phase != skydive.PhaseRunning || got.HumanPreempted || got.Revoked ||
		got.Generation != 2 || got.HumanEpoch != 9 {
		t.Fatalf("owner reset state = %+v", got)
	}
	// A delayed snapshot at or below the reset generation cannot re-trigger a reset or upgrade the mode.
	preempt.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 6, ApprovalRevision: 3, Generation: 1, HumanEpoch: 9})
	if got := preempt.Snapshot(); got.Mode != skydive.ModeCopilot || got.Phase != skydive.PhaseRunning || got.Generation != 2 || got.LeaseEpoch != 0 {
		t.Fatalf("delayed pre-reset snapshot changed state: %+v", got)
	}
	// A stale preemption with a lower human epoch than the local floor is ignored.
	preempt.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhasePaused, HumanPreempted: true, HumanEpoch: 8})
	if got := preempt.Snapshot(); got.Mode != skydive.ModeCopilot || got.Phase != skydive.PhaseRunning || got.HumanPreempted {
		t.Fatalf("stale preemption snapshot changed state: %+v", got)
	}
}

func TestCallReconcileEpochlessHubPreemptionAfterReset(t *testing.T) {
	var kinds []skydive.InterruptKind
	limits := skydive.VideoLimits{MaxWidth: 100, MaxHeight: 100, MaxBytes: 64, MaxFPS: 1000, MinFPS: 1, Queue: 4}
	call := NewCall(callTestCaps(), true, skydive.ModeAutopilot, 5, 2, limits, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	call.HumanPreempted(9)
	call.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhaseRunning, Generation: 2, HumanEpoch: 12})
	if st := call.Snapshot(); st.Mode != skydive.ModeCopilot || st.Phase != skydive.PhaseRunning || st.HumanPreempted || st.HumanEpoch != 12 {
		t.Fatalf("owner reset state = %+v", st)
	}
	kinds = nil
	call.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhasePaused, HumanPreempted: true, HumanEpoch: 11})
	if st := call.Snapshot(); st.Mode != skydive.ModeCopilot || st.Phase != skydive.PhaseRunning || st.HumanPreempted || st.HumanEpoch != 12 {
		t.Fatalf("explicit stale preemption changed state: %+v", st)
	}
	if len(kinds) != 0 {
		t.Fatalf("stale preemption fired hooks: %v", kinds)
	}
	frame := skydive.ScreenFrame{Data: []byte{1}, Width: 10, Height: 10, Format: skydive.VideoFormatJPEG, Seq: 1}
	if res := call.video.SubmitAt(frame, time.Unix(1000, 0)); res.Status != skydive.VideoAccepted {
		t.Fatalf("submit = %+v", res)
	}
	// The hub error state carries no human epoch; it must still downgrade after an owner reset and keep the floor.
	call.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhasePaused, HumanPreempted: true})
	if st := call.Snapshot(); st.Mode != skydive.ModeCopilot || st.Phase != skydive.PhasePaused || !st.HumanPreempted || st.HumanEpoch != 12 {
		t.Fatalf("epochless hub preemption state = %+v", st)
	}
	if len(kinds) != 1 || kinds[0] != skydive.InterruptHumanPreempt {
		t.Fatalf("epochless hub preemption hooks = %v", kinds)
	}
	if queued := call.VideoStats().Queued; queued != 0 {
		t.Fatalf("queued after epochless preemption = %d, want 0", queued)
	}
	call.HumanPreempted(0)
	if st := call.Snapshot(); st.HumanEpoch != 12 || !st.HumanPreempted || st.Phase != skydive.PhasePaused {
		t.Fatalf("HumanPreempted(0) regressed state = %+v", st)
	}
}

func TestCallReconcileResetAppliesNewerAutopilotLease(t *testing.T) {
	var kinds []skydive.InterruptKind
	call := NewCall(callTestCaps(), false, skydive.ModeAutopilot, 5, 2, skydive.VideoLimits{}, func(kind skydive.InterruptKind) {
		kinds = append(kinds, kind)
	})
	call.EmergencyStop("local stop")
	kinds = nil
	call.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 6, ApprovalRevision: 3, Generation: 1, HumanEpoch: 0})
	st := call.Snapshot()
	if st.Mode != skydive.ModeAutopilot || st.Phase != skydive.PhaseRunning || st.LeaseEpoch != 6 || st.ApprovalRevision != 3 || st.Generation != 1 {
		t.Fatalf("reset into autopilot state = %+v", st)
	}
	var se *skydive.Error
	if err := call.AuthorizeBatch(5, 2); !errors.As(err, &se) || se.Code != skydive.CodeStaleLease {
		t.Fatalf("pre-reset lease authorized after reset: %v", err)
	}
	if err := call.AuthorizeBatch(6, 3); err != nil {
		t.Fatalf("new lease after reset refused: %v", err)
	}
	if len(kinds) != 0 {
		t.Fatalf("owner reset fired hooks: %v", kinds)
	}
}

func TestCallReconcileUnchangedAutopilotRenewsLeaseAndApproval(t *testing.T) {
	call := NewCall(callTestCaps(), false, skydive.ModeAutopilot, 5, 2, skydive.VideoLimits{}, nil)
	if err := call.AuthorizeBatch(5, 2); err != nil {
		t.Fatalf("initial lease refused: %v", err)
	}
	// Same lease epoch with a newer approval revision applies in-place.
	call.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 5, ApprovalRevision: 3})
	if st := call.Snapshot(); st.Mode != skydive.ModeAutopilot || st.LeaseEpoch != 5 || st.ApprovalRevision != 3 {
		t.Fatalf("approval renewal state = %+v", st)
	}
	if err := call.AuthorizeBatch(5, 3); err != nil {
		t.Fatalf("renewed approval refused: %v", err)
	}
	var se *skydive.Error
	if err := call.AuthorizeBatch(5, 2); !errors.As(err, &se) || se.Code != skydive.CodeStaleApproval {
		t.Fatalf("old approval still authorized: %v", err)
	}
	// A newer lease epoch applies and retires the old one.
	call.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 6, ApprovalRevision: 2})
	if st := call.Snapshot(); st.LeaseEpoch != 6 || st.ApprovalRevision != 2 {
		t.Fatalf("lease renewal state = %+v", st)
	}
	if err := call.AuthorizeBatch(6, 2); err != nil {
		t.Fatalf("renewed lease refused: %v", err)
	}
	if err := call.AuthorizeBatch(5, 3); !errors.As(err, &se) || se.Code != skydive.CodeStaleLease {
		t.Fatalf("old lease authorized after renewal: %v", err)
	}
	// Stale lower lease or approval snapshots never regress the active binding.
	call.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 4, ApprovalRevision: 9})
	call.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 6, ApprovalRevision: 1})
	if st := call.Snapshot(); st.LeaseEpoch != 6 || st.ApprovalRevision != 2 {
		t.Fatalf("stale bindings regressed state = %+v", st)
	}
	if err := call.AuthorizeBatch(6, 2); err != nil {
		t.Fatalf("active binding after stale snapshots refused: %v", err)
	}
}

func TestCallReconcileAdoptsNewerGenerationWithCurrentLease(t *testing.T) {
	call := NewCall(callTestCaps(), false, skydive.ModeAutopilot, 5, 2, skydive.VideoLimits{}, nil)
	call.Reconcile(skydive.State{Mode: skydive.ModeAutopilot, Phase: skydive.PhaseRunning, LeaseEpoch: 5, ApprovalRevision: 2, Generation: 3, HumanEpoch: 0})
	st := call.Snapshot()
	if st.Mode != skydive.ModeAutopilot || st.Phase != skydive.PhaseRunning || st.Generation != 3 || st.LeaseEpoch != 5 || st.ApprovalRevision != 2 {
		t.Fatalf("fresh call adopting hub generation = %+v", st)
	}
	if err := call.AuthorizeBatch(5, 2); err != nil {
		t.Fatalf("adopted active lease refused: %v", err)
	}
	var se *skydive.Error
	if err := call.AuthorizeBatch(4, 2); !errors.As(err, &se) || se.Code != skydive.CodeStaleLease {
		t.Fatalf("older lease authorized after adoption: %v", err)
	}
}
