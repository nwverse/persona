package controller

import (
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
	call.Reconcile(skydive.State{Mode: skydive.ModeCopilot, Phase: skydive.PhaseRunning})
	if st := call.Snapshot(); st.Mode != skydive.ModeCopilot || st.Phase != skydive.PhaseRunning {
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
