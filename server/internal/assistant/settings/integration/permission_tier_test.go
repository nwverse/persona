package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUnifiedPermissionTierHTTPAndRollingUpgradeCompat(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newPermissionSettingsHub()
	s := newPermissionManager(t, f, st, "assistant")

	type tierView struct {
		PermissionTier                string `json:"permission_tier"`
		DefaultPermissionMode         string `json:"default_permission_mode"`
		OrchestrationPolicy           string `json:"orchestration_policy"`
		AutoApproveReversibleSettings bool   `json:"auto_approve_reversible_settings"`
		ParkWatchAutoApprove          bool   `json:"park_watch_auto_approve"`
	}
	readView := func(mgr *assistant.Service) tierView {
		t.Helper()
		w := assistantHTTPRequest(t, mgr, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/assistant = %d %s", w.Code, w.Body.String())
		}
		var v tierView
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	// 1. Fresh install defaults to "default" (fail-closed) with guided orchestration and no auto-approvals.
	initial := readView(s)
	if initial.PermissionTier != proto.ModeDefault || initial.OrchestrationPolicy != settings.OrchestrationGuided ||
		initial.AutoApproveReversibleSettings || initial.ParkWatchAutoApprove {
		t.Fatalf("fresh install view = %+v", initial)
	}

	// 2. Escalating to full access without confirm_autonomous=true is rejected atomically.
	for _, body := range []string{
		`{"permission_tier":"bypassPermissions"}`,
		`{"permission_tier":"bypassPermissions","confirm_autonomous":false}`,
		`{"permission_tier":"autonomous"}`,
	} {
		w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body=%s: status=%d want 400 body=%s", body, w.Code, w.Body.String())
		}
		var errBody struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &errBody); err != nil || errBody.Code != settings.CodeFullAccessConfirmRequired {
			t.Fatalf("body=%s: error=%s want code=%s", body, w.Body.String(), settings.CodeFullAccessConfirmRequired)
		}
	}

	// 3. Switching to "auto" requires no full-access confirmation and enables reversible settings only.
	w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"permission_tier":"auto"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT auto = %d %s", w.Code, w.Body.String())
	}
	autoView := readView(s)
	if autoView.PermissionTier != "auto" || autoView.DefaultPermissionMode != "auto" ||
		autoView.OrchestrationPolicy != settings.OrchestrationGuided ||
		!autoView.AutoApproveReversibleSettings || autoView.ParkWatchAutoApprove {
		t.Fatalf("auto view = %+v", autoView)
	}

	// 4. Escalating to "bypassPermissions" with confirm_autonomous=true enables full access & autonomous orchestration.
	w = assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"permission_tier":"bypassPermissions","confirm_autonomous":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT bypassPermissions = %d %s", w.Code, w.Body.String())
	}
	fullView := readView(s)
	if fullView.PermissionTier != proto.ModeBypass || fullView.DefaultPermissionMode != proto.ModeBypass ||
		fullView.OrchestrationPolicy != settings.OrchestrationAutonomous ||
		!fullView.AutoApproveReversibleSettings || !fullView.ParkWatchAutoApprove {
		t.Fatalf("full-access view = %+v", fullView)
	}

	// 5. Reload from store preserves unified tier and derived effects.
	reloaded := newPermissionManager(t, f, st, "assistant")
	if got := readView(reloaded); got != fullView {
		t.Fatalf("reloaded view = %+v, want %+v", got, fullView)
	}

	// 6. Legacy client downgrading orchestration_policy to guided keeps permission_tier consistent (never stuck at bypassPermissions).
	w = assistantHTTPRequest(t, reloaded, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"orchestration_policy":"guided"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy PUT guided = %d %s", w.Code, w.Body.String())
	}
	downgraded := readView(reloaded)
	if downgraded.PermissionTier != proto.ModeDefault || downgraded.OrchestrationPolicy != settings.OrchestrationGuided ||
		downgraded.AutoApproveReversibleSettings || downgraded.ParkWatchAutoApprove {
		t.Fatalf("legacy guided downgrade view = %+v", downgraded)
	}

	// 7. Legacy mode values written to permission_tier normalize deterministically to default without escalating.
	for _, legacy := range []string{"acceptEdits", "plan", "guided", "model_led"} {
		w = assistantHTTPRequest(t, reloaded, http.MethodPut, "/api/v1/assistant", "assistant", "full",
			`{"permission_tier":"`+legacy+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT legacy %q = %d %s", legacy, w.Code, w.Body.String())
		}
		v := readView(reloaded)
		if v.PermissionTier != proto.ModeDefault || v.DefaultPermissionMode != proto.ModeDefault || v.OrchestrationPolicy != settings.OrchestrationGuided {
			t.Fatalf("legacy %q view = %+v", legacy, v)
		}
	}
}
