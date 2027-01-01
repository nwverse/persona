package hubhealth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWriteWakingResponseDefaultsAndHeaders(t *testing.T) {
	cases := []struct {
		name          string
		stage         string
		retryIn       int
		reason        string
		wantStage     hubhealth.WakeStage
		wantError     string
		wantRetry     int
		wantRetryHdr  string
		wantReason    string
		wantHasReason bool
	}{
		{
			name:          "empty stage and zero retry use defaults",
			stage:         "",
			retryIn:       0,
			reason:        "",
			wantStage:     proto.WakeStageWaking,
			wantError:     "Persona server is waking up; please try again shortly",
			wantRetry:     hubhealth.DefaultWakeRetryAfterSeconds,
			wantRetryHdr:  "2",
			wantHasReason: false,
		},
		{
			name:          "negative retry clamps to default",
			stage:         "starting",
			retryIn:       -10,
			reason:        "  cold_start  ",
			wantStage:     proto.WakeStageStarting,
			wantError:     "Persona server is starting up; please try again shortly",
			wantRetry:     hubhealth.DefaultWakeRetryAfterSeconds,
			wantRetryHdr:  "2",
			wantReason:    "cold_start",
			wantHasReason: true,
		},
		{
			name:          "whitespace and uppercase stage normalize",
			stage:         "  PROVISIONING ",
			retryIn:       5,
			reason:        "allocating_runtime",
			wantStage:     proto.WakeStageProvisioning,
			wantError:     "Persona server is being prepared; please try again shortly",
			wantRetry:     5,
			wantRetryHdr:  "5",
			wantReason:    "allocating_runtime",
			wantHasReason: true,
		},
		{
			name:          "unrecognized stage falls back to waking and large retry clamps to max",
			stage:         "custom_vendor_stage",
			retryIn:       999,
			reason:        "   ",
			wantStage:     proto.WakeStageWaking,
			wantError:     "Persona server is waking up; please try again shortly",
			wantRetry:     hubhealth.MaxWakeRetryAfterSeconds,
			wantRetryHdr:  "60",
			wantHasReason: false,
		},
		{
			name:          "minimum positive retry of 1 is preserved",
			stage:         "waking",
			retryIn:       1,
			reason:        "",
			wantStage:     proto.WakeStageWaking,
			wantError:     "Persona server is waking up; please try again shortly",
			wantRetry:     1,
			wantRetryHdr:  "1",
			wantHasReason: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hubhealth.NormalizeWakeStage(tc.stage); got != tc.wantStage {
				t.Errorf("NormalizeWakeStage(%q) = %q, want %q", tc.stage, got, tc.wantStage)
			}

			rec := httptest.NewRecorder()
			hubhealth.WriteWakingResponse(rec, tc.stage, tc.retryIn, tc.reason)

			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want %q", got, "no-store")
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want %q", got, "application/json")
			}
			if got := rec.Header().Get("Retry-After"); got != tc.wantRetryHdr {
				t.Errorf("Retry-After = %q, want %q", got, tc.wantRetryHdr)
			}

			var raw map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatalf("decode raw JSON: %v", err)
			}
			if raw["error"] != tc.wantError {
				t.Errorf("raw error = %#v, want %q", raw["error"], tc.wantError)
			}
			_, hasReason := raw["reason"]
			if hasReason != tc.wantHasReason {
				t.Errorf("reason key presence = %v, want %v (body=%s)", hasReason, tc.wantHasReason, rec.Body.String())
			}

			var resp hubhealth.WakingResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode WakingResponse: %v", err)
			}
			if resp.Ready {
				t.Errorf("Ready = true, want false")
			}
			if resp.Message != tc.wantError {
				t.Errorf("Message = %q, want %q", resp.Message, tc.wantError)
			}
			if resp.Code != proto.CodeHubWaking {
				t.Errorf("Code = %q, want %q", resp.Code, proto.CodeHubWaking)
			}
			if !resp.Retryable {
				t.Errorf("Retryable = false, want true")
			}
			if resp.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", resp.Reason, tc.wantReason)
			}
			if resp.WakeState.Stage != tc.wantStage {
				t.Errorf("WakeState.Stage = %q, want %q", resp.WakeState.Stage, tc.wantStage)
			}
			if resp.WakeState.RetryAfterSeconds != tc.wantRetry {
				t.Errorf("WakeState.RetryAfterSeconds = %d, want %d", resp.WakeState.RetryAfterSeconds, tc.wantRetry)
			}
		})
	}
}

func TestHubStatusFrameSerialization(t *testing.T) {
	frame := hubhealth.HubStatusFrame("starting", 3)
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal HubStatusFrame: %v", err)
	}
	const want = `{"type":"hub_status","state":"waking","stage":"starting","retry_after_seconds":3}`
	if string(raw) != want {
		t.Fatalf("HubStatusFrame JSON = %s, want %s", raw, want)
	}

	fallback := hubhealth.HubStatusFrame("unknown", 0)
	rawFallback, err := json.Marshal(fallback)
	if err != nil {
		t.Fatalf("marshal fallback HubStatusFrame: %v", err)
	}
	const wantFallback = `{"type":"hub_status","state":"waking","stage":"waking","retry_after_seconds":2}`
	if string(rawFallback) != wantFallback {
		t.Fatalf("fallback HubStatusFrame JSON = %s, want %s", rawFallback, wantFallback)
	}
}

func TestWriteReadyResponseUnchanged(t *testing.T) {
	t.Run("public ready ok", func(t *testing.T) {
		rec := httptest.NewRecorder()
		hubhealth.WriteReadyResponse(rec, true, false, "", "", true, 0, 0, 0)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if rec.Header().Get("Retry-After") != "" {
			t.Errorf("unexpected Retry-After header on ready response: %q", rec.Header().Get("Retry-After"))
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode ready body: %v", err)
		}
		if len(body) != 1 || body["ready"] != true {
			t.Fatalf("ready body = %#v, want only ready=true", body)
		}
	})

	t.Run("public ready 503 preserves existing shape without wake_state", func(t *testing.T) {
		rec := httptest.NewRecorder()
		hubhealth.WriteReadyResponse(rec, false, false, "center_unreachable", "", false, 0, 0, 0)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode 503 ready body: %v", err)
		}
		if body["ready"] != false || body["reason"] != "center_unreachable" {
			t.Fatalf("503 ready body = %#v", body)
		}
		if _, hasWake := body["wake_state"]; hasWake {
			t.Errorf("WriteReadyResponse unexpectedly emitted wake_state: %#v", body)
		}
		if _, hasCode := body["code"]; hasCode {
			t.Errorf("WriteReadyResponse unexpectedly emitted code: %#v", body)
		}
	})

	t.Run("trusted ready includes diagnostics unchanged", func(t *testing.T) {
		rec := httptest.NewRecorder()
		hubhealth.WriteReadyResponse(rec, false, true, "db_unreachable", "ready_trip", false, 2, 7, 12.5)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode trusted ready body: %v", err)
		}
		if body["stage"] != "ready_trip" || body["hub_db_reachable"] != false || body["aged_idle_in_tx"] != float64(2) {
			t.Fatalf("trusted ready diagnostics changed: %#v", body)
		}
	})
}
