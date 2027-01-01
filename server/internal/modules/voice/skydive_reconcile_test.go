package voice

import (
	"encoding/json"
	"strings"
	"testing"

	skydivecore "github.com/nwverse/persona/server/internal/skydive/contract"
	skydivectl "github.com/nwverse/persona/server/internal/skydive/controller"
)

func skydiveAutopilotCall(t *testing.T, hub *fakeHub) (*app, *conversation, *fakeUpstream) {
	t.Helper()
	pl, up := skydiveRealtimePlugin(t, hub)
	start := map[string]any{"type": "start", "skydive": map[string]any{
		"enabled": true, "video": true, "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2,
	}}
	a, conv := openCallForTest(t, pl, start, false)
	a.until(ofType("ready"))
	waitFor(t, "skydive call negotiated", func() bool { return conv.skydive.Load() != nil })
	return a, conv, up
}

func queueOneVideoFrame(t *testing.T, conv *conversation) *skydivectl.Call {
	t.Helper()
	sk := conv.skydive.Load()
	if sk == nil {
		t.Fatal("skydive call not negotiated")
	}
	res, ok := sk.SubmitVideo(skydivecore.ScreenFrame{Data: []byte{1, 2, 3}, Width: 64, Height: 48, Format: skydivecore.VideoFormatJPEG, Seq: 1})
	if !ok || res.Status != skydivecore.VideoAccepted || sk.VideoStats().Queued != 1 {
		t.Fatalf("video submit = %+v ok=%v stats=%+v", res, ok, sk.VideoStats())
	}
	return sk
}

func TestSkydiveExternalStateStopInterruptsAndDropsVideo(t *testing.T) {
	hub := newFakeHub(t)
	a, conv, up := skydiveAutopilotCall(t, hub)
	sk := conv.skydive.Load()

	// Announce the call's machine so the active session polls its authoritative hub state.
	a.send(map[string]any{"type": "skydive_mode", "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2, "machine_id": "mac-1"})
	waitFor(t, "mode frame applied", func() bool {
		st := sk.Snapshot()
		return st.Mode == skydivecore.ModeAutopilot && st.Phase == skydivecore.PhaseRunning
	})
	waitFor(t, "hub received mode change", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.skydiveModes) >= 1
	})

	// Emergency Stop triggered from another surface (Web/Desktop/another call).
	hub.mu.Lock()
	hub.skydiveMode, hub.skydivePhase = "emergency_stop", "stopped"
	hub.mu.Unlock()
	a.send(map[string]any{"type": "skydive_video", "frame": b64([]byte{1, 2, 3}), "format": "jpeg", "width": 64, "height": 48, "seq": 2})
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "emergency_stop" && s["phase"] == "stopped"
	})
	up.nextMatch("external stop response.cancel", func(f map[string]any) bool {
		return f["type"] == "response.cancel"
	})
	waitFor(t, "hub state poll used", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.skydiveStateReads > 0
	})
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeEmergencyStop || st.Phase != skydivecore.PhaseStopped || !st.Revoked {
		t.Fatalf("local state after external stop = %+v", st)
	}
	if q := sk.VideoStats().Queued; q != 0 {
		t.Fatalf("queued video frames after external stop = %d, want 0", q)
	}
}

func TestSkydiveExternalStateHumanPreemptedDowngradesAndInterrupts(t *testing.T) {
	hub := newFakeHub(t)
	a, conv, up := skydiveAutopilotCall(t, hub)
	sk := conv.skydive.Load()
	a.send(map[string]any{"type": "skydive_mode", "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2, "machine_id": "mac-1"})
	waitFor(t, "mode frame applied", func() bool { return sk.Snapshot().Mode == skydivecore.ModeAutopilot })
	waitFor(t, "hub received mode change", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.skydiveModes) >= 1
	})
	hub.mu.Lock()
	hub.skydiveHumanPreempt = true
	hub.mu.Unlock()
	a.send(map[string]any{"type": "skydive_video", "frame": b64([]byte{1, 2, 3}), "format": "jpeg", "width": 64, "height": 48, "seq": 3})
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "copilot" && s["phase"] == "paused" && s["human_preempted"] == true
	})
	up.nextMatch("human preempted interrupt", func(f map[string]any) bool {
		b, _ := json.Marshal(f)
		return strings.Contains(string(b), "skydive_human_preempted")
	})
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhasePaused || !st.HumanPreempted || !st.Revoked {
		t.Fatalf("local state after external human preemption = %+v", st)
	}
	if q := sk.VideoStats().Queued; q != 0 {
		t.Fatalf("queued video frames after human preemption = %d, want 0", q)
	}
}

func TestSkydiveBatchStoppedErrorInterruptsAndDropsVideo(t *testing.T) {
	hub := newFakeHub(t)
	a, conv, up := skydiveAutopilotCall(t, hub)
	sk := queueOneVideoFrame(t, conv)
	hub.mu.Lock()
	hub.skydiveBatchError = string(skydivecore.CodeStopped)
	hub.mu.Unlock()
	c := upstreamConn(t, up)
	up.send(c, map[string]any{"type": "response.function_call_arguments.done", "call_id": "call-stop", "name": "skydive_control", "arguments": validVoiceBatchJSON(t)})
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "emergency_stop" && s["phase"] == "stopped"
	})
	up.nextMatch("stopped batch response.cancel", func(f map[string]any) bool {
		return f["type"] == "response.cancel"
	})
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeEmergencyStop || st.Phase != skydivecore.PhaseStopped {
		t.Fatalf("local state after skydive_stopped error = %+v", st)
	}
	if q := sk.VideoStats().Queued; q != 0 {
		t.Fatalf("queued video frames after skydive_stopped error = %d, want 0", q)
	}
}

func TestSkydiveModeStoppedErrorInterruptsAndDropsVideo(t *testing.T) {
	hub := newFakeHub(t)
	a, conv, up := skydiveAutopilotCall(t, hub)
	sk := queueOneVideoFrame(t, conv)
	hub.mu.Lock()
	hub.skydiveModeError = string(skydivecore.CodeStopped)
	hub.mu.Unlock()
	c := upstreamConn(t, up)
	up.send(c, map[string]any{"type": "response.function_call_arguments.done", "call_id": "call-mode-stop", "name": "skydive_mode",
		"arguments": `{"machine_id":"mac-1","mode":"copilot"}`})
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "emergency_stop" && s["phase"] == "stopped"
	})
	up.nextMatch("stopped mode response.cancel", func(f map[string]any) bool {
		return f["type"] == "response.cancel"
	})
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeEmergencyStop || st.Phase != skydivecore.PhaseStopped {
		t.Fatalf("local state after mode skydive_stopped error = %+v", st)
	}
	if q := sk.VideoStats().Queued; q != 0 {
		t.Fatalf("queued video frames after mode skydive_stopped error = %d, want 0", q)
	}
}

func TestSkydiveHubHumanPreemptedDowngradesImmediatelyAndInterrupts(t *testing.T) {
	hub := newFakeHub(t)
	a, conv, up := skydiveAutopilotCall(t, hub)
	sk := queueOneVideoFrame(t, conv)
	hub.mu.Lock()
	hub.skydivePreempt = true
	hub.mu.Unlock()
	c := upstreamConn(t, up)
	up.send(c, map[string]any{"type": "response.function_call_arguments.done", "call_id": "call-preempt", "name": "skydive_control", "arguments": validVoiceBatchJSON(t)})
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "copilot" && s["phase"] == "paused" && s["human_preempted"] == true
	})
	up.nextMatch("hub human preempted interrupt", func(f map[string]any) bool {
		b, _ := json.Marshal(f)
		return strings.Contains(string(b), "skydive_human_preempted")
	})
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhasePaused || !st.HumanPreempted || !st.Revoked {
		t.Fatalf("local state after hub human_preempted = %+v", st)
	}
	if q := sk.VideoStats().Queued; q != 0 {
		t.Fatalf("queued video frames after hub human_preempted = %d, want 0", q)
	}
}

func skydiveVideoOffCall(t *testing.T, hub *fakeHub) (*app, *conversation, *fakeUpstream, *skydivectl.Call) {
	t.Helper()
	pl, up := skydiveRealtimePlugin(t, hub)
	start := map[string]any{"type": "start", "skydive": map[string]any{
		"enabled": true, "video": false, "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2,
	}}
	a, conv := openCallForTest(t, pl, start, false)
	a.until(ofType("ready"))
	waitFor(t, "skydive call negotiated", func() bool { return conv.skydive.Load() != nil })
	sk := conv.skydive.Load()
	a.send(map[string]any{"type": "skydive_mode", "mode": "autopilot", "lease_epoch": 5, "approval_revision": 2, "machine_id": "mac-1"})
	waitFor(t, "hub received mode change", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.skydiveModes) >= 1
	})
	return a, conv, up, sk
}

func TestSkydiveIdleExternalStopWithoutVideoInterrupts(t *testing.T) {
	hub := newFakeHub(t)
	a, _, up, sk := skydiveVideoOffCall(t, hub)
	if sk.Options().Video {
		t.Fatalf("test call must negotiate video off: options=%+v", sk.Options())
	}
	if _, ok := sk.SubmitVideo(skydivecore.ScreenFrame{Data: []byte{1}, Width: 1, Height: 1, Format: skydivecore.VideoFormatJPEG}); ok {
		t.Fatal("video-off call accepted a screen frame")
	}
	hub.mu.Lock()
	hub.skydiveMode, hub.skydivePhase = "emergency_stop", "stopped"
	hub.mu.Unlock()
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "emergency_stop" && s["phase"] == "stopped"
	})
	up.nextMatch("idle external stop response.cancel", func(f map[string]any) bool { return f["type"] == "response.cancel" })
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeEmergencyStop || st.Phase != skydivecore.PhaseStopped || !st.Revoked {
		t.Fatalf("local state after idle external stop = %+v", st)
	}
}

func TestSkydiveIdleExternalStopWithUnavailableStateStillInterrupts(t *testing.T) {
	hub := newFakeHub(t)
	a, _, up, sk := skydiveVideoOffCall(t, hub)
	hub.mu.Lock()
	hub.skydiveUnavailable = true
	hub.skydiveMode, hub.skydivePhase = "emergency_stop", "stopped"
	hub.mu.Unlock()
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "emergency_stop" && s["phase"] == "stopped"
	})
	up.nextMatch("unavailable idle stop response.cancel", func(f map[string]any) bool { return f["type"] == "response.cancel" })
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeEmergencyStop || st.Phase != skydivecore.PhaseStopped || !st.Revoked {
		t.Fatalf("local state after unavailable external stop = %+v", st)
	}
}

func TestSkydiveIdleExternalHumanPreemptedWithoutVideoInterrupts(t *testing.T) {
	hub := newFakeHub(t)
	a, _, up, sk := skydiveVideoOffCall(t, hub)
	hub.mu.Lock()
	hub.skydiveHumanPreempt = true
	hub.mu.Unlock()
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "copilot" && s["phase"] == "paused" && s["human_preempted"] == true
	})
	up.nextMatch("idle human preempted interrupt", func(f map[string]any) bool {
		b, _ := json.Marshal(f)
		return strings.Contains(string(b), "skydive_human_preempted")
	})
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhasePaused || !st.HumanPreempted || !st.Revoked {
		t.Fatalf("local state after idle human preemption = %+v", st)
	}
}

func TestReconcileHubErrorAfterResetPreservesEpochAndDowngrades(t *testing.T) {
	hub := newFakeHub(t)
	_, conv, _ := skydiveAutopilotCall(t, hub)
	sk := queueOneVideoFrame(t, conv)
	sk.HumanPreempted(9)
	sk.Reconcile(skydivecore.State{Mode: skydivecore.ModeCopilot, Phase: skydivecore.PhaseRunning, Generation: 1, HumanEpoch: 12})
	if st := sk.Snapshot(); st.Phase != skydivecore.PhaseRunning || st.HumanPreempted || st.HumanEpoch != 12 {
		t.Fatalf("owner reset state = %+v", st)
	}
	reconcileHubError(sk, string(skydivecore.CodeHumanPreempted), "human preempted")
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhasePaused || !st.HumanPreempted || st.HumanEpoch != 12 {
		t.Fatalf("epochless human_preempted error after reset = %+v", st)
	}
	sk.Reconcile(skydivecore.State{Mode: skydivecore.ModeCopilot, Phase: skydivecore.PhaseRunning, Generation: 2, HumanEpoch: 15})
	reconcileHubError(sk, string(skydivecore.CodePaused), "paused")
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhasePaused || !st.HumanPreempted || st.HumanEpoch != 15 {
		t.Fatalf("epochless paused error after reset = %+v", st)
	}
	if queued := sk.VideoStats().Queued; queued != 0 {
		t.Fatalf("queued after epochless paused error = %d, want 0", queued)
	}
}

func TestSkydiveIdleExternalModeChangePushesStateToApp(t *testing.T) {
	hub := newFakeHub(t)
	a, _, up, sk := skydiveVideoOffCall(t, hub)
	_ = up
	hub.mu.Lock()
	hub.skydiveMode, hub.skydivePhase = "copilot", "running"
	hub.mu.Unlock()
	a.until(func(f map[string]any) bool {
		s, ok := skydiveStateOf(f)
		return ok && s["mode"] == "copilot" && s["phase"] == "running"
	})
	if st := sk.Snapshot(); st.Mode != skydivecore.ModeCopilot || st.Phase != skydivecore.PhaseRunning {
		t.Fatalf("local state after external mode change = %+v", st)
	}
}
