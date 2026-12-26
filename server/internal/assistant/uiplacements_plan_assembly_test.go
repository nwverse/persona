package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestProductionAssemblyUIPlacementPlanCapabilityMatchesCatalog guards the production Manager assembly:
//   - Production New(...) injects uiplacementscatalog.DefaultReleasedSource() once via Service.uiPlacementsReleased,
//     satisfying both ReleasedSource and PlanCatalogSource, and announces ui_placements_plan_v1.
//   - All five hosts have non-empty released buckets consistent with the public catalog, and ProtectedEntries,
//     VisibilityLockedEntries, LegacyFoldTarget, and PresetGlobalTargets match the catalog.
//   - When Service.uiPlacementsReleased is nil (not injected), ui_placements_plan_v1 is not announced.
func TestProductionAssemblyUIPlacementPlanCapabilityMatchesCatalog(t *testing.T) {
	store := &platformtest.MemStore{}
	svc, _ := navigationService(t, store)

	// Read the real production public placement state through Service.ServeHTTP.
	getReq := httptest.NewRequest(http.MethodGet, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1+"&composer_slots=1", nil)
	getReq.Header.Set(assistantwire.UIPlacementHubHeader, "example-hub")
	getW := httptest.NewRecorder()
	svc.ServeHTTP(getW, getReq)
	if getW.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", assistantwire.UIPlacementsPath, getW.Code, getW.Body.String())
	}
	var state assistantwire.UIPlacementState
	if err := json.Unmarshal(getW.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode placement state: %v", err)
	}

	// Inspect the capabilities assembled by production BusHub for this Service.
	bh := NewBusHub(BusOptions{
		Hub:   "http://127.0.0.1:0",
		Token: "test-token",
		Logf:  testLogf(t),
	})
	bh.svc = svc
	caps := bh.status.Hello().Capabilities
	if !slices.Contains(caps, assistantwire.CapabilityUIPlacementsPlanV1) {
		t.Fatalf("production assembly with real catalog must announce %s, got %v", assistantwire.CapabilityUIPlacementsPlanV1, caps)
	}
	if svc.uiPlacementsReleased == nil {
		t.Fatalf("production assembly announced %s with nil uiPlacementsReleased", assistantwire.CapabilityUIPlacementsPlanV1)
	}
	planCatalog, ok := svc.uiPlacementsReleased.(uiplacementshttp.PlanCatalogSource)
	if !ok {
		t.Fatalf("production uiPlacementsReleased (%T) must implement PlanCatalogSource", svc.uiPlacementsReleased)
	}

	expected := uiplacementscatalog.DefaultReleasedSource()
	for _, host := range assistantwire.UIPlacementHosts {
		buckets := svc.uiPlacementsReleased.ReleasedForHost(host)
		wantBuckets := expected.ReleasedForHost(host)
		if len(buckets) == 0 {
			t.Fatalf("production assembly announced %s with empty ReleasedForHost(%q)", assistantwire.CapabilityUIPlacementsPlanV1, host)
		}
		if len(buckets) != len(wantBuckets) {
			t.Fatalf("ReleasedForHost(%q) len=%d, want %d", host, len(buckets), len(wantBuckets))
		}
		for i := range buckets {
			if buckets[i].Scope != wantBuckets[i].Scope || buckets[i].RegionID != wantBuckets[i].RegionID || buckets[i].Mount != wantBuckets[i].Mount {
				t.Fatalf("ReleasedForHost(%q)[%d] = (%s,%s,%s), want (%s,%s,%s)",
					host, i, buckets[i].Scope, buckets[i].RegionID, buckets[i].Mount,
					wantBuckets[i].Scope, wantBuckets[i].RegionID, wantBuckets[i].Mount)
			}
		}
	}
	if !slices.Equal(planCatalog.ProtectedEntries(), expected.ProtectedEntries()) {
		t.Fatalf("ProtectedEntries = %+v, want catalog match %+v", planCatalog.ProtectedEntries(), expected.ProtectedEntries())
	}
	if !slices.Equal(planCatalog.VisibilityLockedEntries(), expected.VisibilityLockedEntries()) || len(planCatalog.VisibilityLockedEntries()) == 0 {
		t.Fatalf("VisibilityLockedEntries = %+v, want non-empty catalog match %+v", planCatalog.VisibilityLockedEntries(), expected.VisibilityLockedEntries())
	}
	if planCatalog.LegacyFoldTarget() == nil || *planCatalog.LegacyFoldTarget() != *expected.LegacyFoldTarget() {
		t.Fatalf("LegacyFoldTarget = %+v, want %+v", planCatalog.LegacyFoldTarget(), expected.LegacyFoldTarget())
	}
	if !slices.Equal(planCatalog.PresetGlobalTargets(uiplacementscatalog.CompactFocusPresetID), expected.PresetGlobalTargets(uiplacementscatalog.CompactFocusPresetID)) ||
		len(planCatalog.PresetGlobalTargets(uiplacementscatalog.CompactFocusPresetID)) == 0 {
		t.Fatalf("PresetGlobalTargets(compact_focus) = %+v, want non-empty catalog match", planCatalog.PresetGlobalTargets(uiplacementscatalog.CompactFocusPresetID))
	}

	// GET /plan works end-to-end through production Service.ServeHTTP.
	planReq := httptest.NewRequest(http.MethodGet,
		assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation&view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1+"&composer_slots=1", nil)
	planReq.Header.Set(assistantwire.UIPlacementHubHeader, "example-hub")
	planW := httptest.NewRecorder()
	svc.ServeHTTP(planW, planReq)
	if planW.Code != http.StatusOK {
		t.Fatalf("production GET /plan: status=%d body=%s", planW.Code, planW.Body.String())
	}

	// Without uiPlacementsReleased injected, BusHub must not announce ui_placements_plan_v1.
	svc.uiPlacementsReleased = nil
	if slices.Contains(bh.status.Hello().Capabilities, assistantwire.CapabilityUIPlacementsPlanV1) {
		t.Fatalf("BusHub announced %s when uiPlacementsReleased was nil", assistantwire.CapabilityUIPlacementsPlanV1)
	}
}
