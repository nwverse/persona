package hubhealth

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultWakeRetryAfterSeconds is the fallback Retry-After delay used when
	// callers omit or pass a non-positive retry interval.
	DefaultWakeRetryAfterSeconds = 2

	// MaxWakeRetryAfterSeconds bounds the Retry-After delay emitted for a
	// waking hub so clients keep polling at a responsive cadence.
	MaxWakeRetryAfterSeconds = 60
)

// WakeStage, WakeState, and WakingResponse re-export the shared waking contract
// types from internal/proto so callers in hub and proxy code can consume them
// directly via hubhealth without introducing application-layer exported records.
type (
	WakeStage      = proto.WakeStage
	WakeState      = proto.WakeState
	WakingResponse = proto.WakingResponse
)

// NormalizeWakeStage maps empty or unrecognized stage strings to a canonical
// domain-neutral wake stage (defaulting to proto.WakeStageWaking).
func NormalizeWakeStage(stage string) proto.WakeStage {
	normalized := proto.WakeStage(strings.ToLower(strings.TrimSpace(stage)))
	if normalized.Valid() {
		return normalized
	}
	return proto.WakeStageWaking
}

func wakingErrorMessage(stage proto.WakeStage) string {
	switch stage {
	case proto.WakeStageStarting:
		return "Persona server is starting up; please try again shortly"
	case proto.WakeStageProvisioning:
		return "Persona server is being prepared; please try again shortly"
	default:
		return "Persona server is waking up; please try again shortly"
	}
}

// ClampWakeRetryAfterSeconds clamps retryAfterSeconds into the valid positive
// range [1, MaxWakeRetryAfterSeconds], defaulting to DefaultWakeRetryAfterSeconds
// when retryAfterSeconds <= 0.
func ClampWakeRetryAfterSeconds(retryAfterSeconds int) int {
	if retryAfterSeconds <= 0 {
		return DefaultWakeRetryAfterSeconds
	}
	if retryAfterSeconds > MaxWakeRetryAfterSeconds {
		return MaxWakeRetryAfterSeconds
	}
	return retryAfterSeconds
}

// NewWakingResponse builds a canonical WakingResponse payload with normalized
// stage, human-readable error message, and clamped retry interval.
func NewWakingResponse(stage string, retryAfterSeconds int, reason string) WakingResponse {
	s := NormalizeWakeStage(stage)
	retry := ClampWakeRetryAfterSeconds(retryAfterSeconds)
	return WakingResponse{
		Ready:     false,
		Message:   wakingErrorMessage(s),
		Code:      proto.CodeHubWaking,
		Retryable: true,
		Reason:    strings.TrimSpace(reason),
		WakeState: WakeState{
			Stage:             s,
			RetryAfterSeconds: retry,
		},
	}
}

// WriteWakingResponse writes a strictly additive HTTP 503 hub_waking JSON
// response with Cache-Control: no-store, Content-Type: application/json, and a
// positive Retry-After header. Existing WriteReadyResponse behavior is untouched.
func WriteWakingResponse(w http.ResponseWriter, stage string, retryAfterSeconds int, reason string) {
	resp := NewWakingResponse(stage, retryAfterSeconds, reason)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", strconv.Itoa(resp.WakeState.RetryAfterSeconds))
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(resp)
}

// HubStatusFrame constructs the optional pre-hello WebSocket status payload
// {"type":"hub_status","state":"waking","stage":"...","retry_after_seconds":...}.
func HubStatusFrame(stage string, retryAfterSeconds int) proto.HubStatusPayload {
	return proto.HubStatusPayload{
		Type:              proto.HubStatusFrameTypeStatus,
		State:             proto.HubStatusStateWaking,
		Stage:             NormalizeWakeStage(stage),
		RetryAfterSeconds: ClampWakeRetryAfterSeconds(retryAfterSeconds),
	}
}
