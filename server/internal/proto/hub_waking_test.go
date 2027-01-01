package proto

import (
	"encoding/json"
	"testing"
)

func TestHubWakingConstantsAndStageValidation(t *testing.T) {
	if CodeHubWaking != "hub_waking" {
		t.Fatalf("CodeHubWaking = %q, want %q", CodeHubWaking, "hub_waking")
	}
	if FrameTypeHubStatus != "hub_status" {
		t.Fatalf("FrameTypeHubStatus = %q, want %q", FrameTypeHubStatus, "hub_status")
	}
	if HubStatusStateWaking != "waking" || !HubStatusStateWaking.Valid() {
		t.Fatalf("HubStatusStateWaking = %q, valid=%v", HubStatusStateWaking, HubStatusStateWaking.Valid())
	}
	if HubStatusState("unknown").Valid() {
		t.Fatal("unknown HubStatusState unexpectedly reported valid")
	}
	if !HubStatusFrameTypeStatus.Valid() || HubStatusFrameType("other").Valid() {
		t.Fatal("HubStatusFrameType.Valid() returned unexpected result")
	}

	for _, stage := range []WakeStage{WakeStageStarting, WakeStageWaking, WakeStageProvisioning} {
		if !stage.Valid() {
			t.Errorf("WakeStage(%q).Valid() = false, want true", stage)
		}
	}
	for _, bad := range []WakeStage{"", "unknown", "STARTING", "ready"} {
		if bad.Valid() {
			t.Errorf("WakeStage(%q).Valid() = true, want false", bad)
		}
	}
}

func TestWakingResponseJSONRoundTrip(t *testing.T) {
	in := WakingResponse{
		Ready:     false,
		Message:   "Persona server is starting up; please try again shortly",
		Code:      CodeHubWaking,
		Retryable: true,
		Reason:    "cold_start",
		WakeState: WakeState{
			Stage:             WakeStageStarting,
			RetryAfterSeconds: 3,
		},
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal WakingResponse: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	if obj["ready"] != false {
		t.Errorf("ready = %#v, want false", obj["ready"])
	}
	if obj["error"] != in.Message {
		t.Errorf("error = %#v, want %q", obj["error"], in.Message)
	}
	if obj["code"] != "hub_waking" {
		t.Errorf("code = %#v, want hub_waking", obj["code"])
	}
	if obj["retryable"] != true {
		t.Errorf("retryable = %#v, want true", obj["retryable"])
	}
	if obj["reason"] != "cold_start" {
		t.Errorf("reason = %#v, want cold_start", obj["reason"])
	}
	ws, ok := obj["wake_state"].(map[string]any)
	if !ok {
		t.Fatalf("wake_state = %#v, want object", obj["wake_state"])
	}
	if ws["stage"] != "starting" || ws["retry_after_seconds"] != float64(3) {
		t.Errorf("wake_state = %#v, want stage=starting retry_after_seconds=3", ws)
	}

	var decoded WakingResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal WakingResponse: %v", err)
	}
	if decoded != in {
		t.Errorf("round-trip mismatch: got %+v, want %+v", decoded, in)
	}
}

func TestHubStatusPayloadJSONShape(t *testing.T) {
	frame := HubStatusPayload{
		Type:              HubStatusFrameTypeStatus,
		State:             HubStatusStateWaking,
		Stage:             WakeStageProvisioning,
		RetryAfterSeconds: 5,
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal HubStatusPayload: %v", err)
	}
	const want = `{"type":"hub_status","state":"waking","stage":"provisioning","retry_after_seconds":5}`
	if string(raw) != want {
		t.Fatalf("HubStatusPayload JSON = %s, want %s", raw, want)
	}
}
