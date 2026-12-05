package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestVisualAnswersAndIntelligentUISettingsLifecycle(t *testing.T) {
	s, f, _ := briefService(t, "Configure visual answers settings")

	put := func(manager, role, body string, status int) string {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", manager, role, body)
		if w.Code != status {
			t.Fatalf("PUT %s (manager=%q role=%q): got %d, want %d: %s", body, manager, role, w.Code, status, w.Body.String())
		}
		return w.Body.String()
	}

	// Verify defaults: density is "auto", Labs flags default off (false).
	w, state := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET default: code=%d", w.Code)
	}
	if state.VisualAnswersDensity != VisualAnswersDensityAuto || state.IntelligentUIV1 || state.VisualAnswersLane2B {
		t.Fatalf("unexpected defaults: density=%q intelligent_ui_v1=%t lane2b=%t",
			state.VisualAnswersDensity, state.IntelligentUIV1, state.VisualAnswersLane2B)
	}

	// Access control: cross-manager, missing manager, read-only role, and invalid density are rejected.
	put("another", "full", `{"intelligent_ui_v1":true}`, http.StatusForbidden)
	put("", "full", `{"visual_answers_density":"compact"}`, http.StatusBadRequest)
	put(s.managerIdentity(), "read", `{"visual_answers_lane2b":true}`, http.StatusForbidden)
	put(s.managerIdentity(), "full", `{"visual_answers_density":"verbose"}`, http.StatusBadRequest)

	// Update all three with matching optimistic locks.
	f.events = nil
	put(s.managerIdentity(), "full", `{
		"visual_answers_density": "compact",
		"expected_visual_answers_density": "auto",
		"intelligent_ui_v1": true,
		"expected_intelligent_ui_v1": false,
		"visual_answers_lane2b": true,
		"expected_visual_answers_lane2b": false
	}`, http.StatusOK)
	w, state = permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || state.VisualAnswersDensity != VisualAnswersDensityCompact || !state.IntelligentUIV1 || !state.VisualAnswersLane2B {
		t.Fatalf("GET after update: code=%d density=%q intelligent_ui_v1=%t lane2b=%t",
			w.Code, state.VisualAnswersDensity, state.IntelligentUIV1, state.VisualAnswersLane2B)
	}
	if !slices.Contains(f.events, string(assistantwire.SettingsChangedEventType)) {
		t.Fatalf("expected %s broadcast, got %+v", assistantwire.SettingsChangedEventType, f.events)
	}

	// Stale expected_* returns 409 configuration_conflict.
	for _, body := range []string{
		`{"visual_answers_density":"text_only","expected_visual_answers_density":"auto"}`,
		`{"intelligent_ui_v1":false,"expected_intelligent_ui_v1":false}`,
		`{"visual_answers_lane2b":false,"expected_visual_answers_lane2b":false}`,
	} {
		conflictBody := put(s.managerIdentity(), "full", body, http.StatusConflict)
		var errResp struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(conflictBody), &errResp); err != nil || errResp.Code != "configuration_conflict" {
			t.Fatalf("expected configuration_conflict for %s, got %s", body, conflictBody)
		}
	}

	// Switch density to text_only and roll Labs flags back off.
	put(s.managerIdentity(), "full", `{
		"visual_answers_density": "text_only",
		"expected_visual_answers_density": "compact",
		"intelligent_ui_v1": false,
		"expected_intelligent_ui_v1": true,
		"visual_answers_lane2b": false,
		"expected_visual_answers_lane2b": true
	}`, http.StatusOK)
	w, state = permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || state.VisualAnswersDensity != VisualAnswersDensityTextOnly || state.IntelligentUIV1 || state.VisualAnswersLane2B {
		t.Fatalf("GET after rollback: code=%d density=%q intelligent_ui_v1=%t lane2b=%t",
			w.Code, state.VisualAnswersDensity, state.IntelligentUIV1, state.VisualAnswersLane2B)
	}
}
