package assistant

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestProductionAssemblyUIPlacementPlanCapabilityMatchesCatalog guards the production Manager assembly:
//   - Without a real catalog source injected, ui_placements_plan_v1 must not be announced, and both GET /plan and
//     PATCH apply_plan must return 503 ui_placements_unavailable.
//   - Whenever ui_placements_plan_v1 is announced in production assembly, the wired PlanCatalogSource must be non-nil,
//     expose non-empty released buckets and protected entries, and stay consistent with the public catalog.
func TestProductionAssemblyUIPlacementPlanCapabilityMatchesCatalog(t *testing.T) {
	store := &platformtest.MemStore{}
	svc, _ := navigationService(t, store)

	// Read the real production public placement state through Service.ServeHTTP.
	getReq := httptest.NewRequest(http.MethodGet, assistantwire.UIPlacementsPath, nil)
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
	announced := slices.Contains(caps, assistantwire.CapabilityUIPlacementsPlanV1)
	catalog := svc.uiPlacementsPlanCatalog()

	if announced {
		if catalog == nil {
			t.Fatalf("production assembly announced %s without a PlanCatalogSource", assistantwire.CapabilityUIPlacementsPlanV1)
		}
		released := catalog.ReleasedBuckets()
		if len(released) == 0 {
			t.Fatalf("production assembly announced %s with empty ReleasedBuckets", assistantwire.CapabilityUIPlacementsPlanV1)
		}
		protected := catalog.ProtectedEntries()
		if len(protected) == 0 {
			t.Fatalf("production assembly announced %s with empty ProtectedEntries", assistantwire.CapabilityUIPlacementsPlanV1)
		}
		// Every released bucket region must exist in the public recommendation baseline.
		knownRegions := make(map[assistantwire.UIPlacementRegionID]bool, len(state.Recommendation.Baseline))
		for _, bucket := range state.Recommendation.Baseline {
			knownRegions[bucket.RegionID] = true
		}
		for _, bucket := range released {
			if !knownRegions[bucket.RegionID] {
				t.Fatalf("released bucket region %q is absent from public recommendation catalog", bucket.RegionID)
			}
		}
		return
	}

	if catalog != nil {
		t.Fatalf("production assembly wired a PlanCatalogSource without announcing %s", assistantwire.CapabilityUIPlacementsPlanV1)
	}

	// While unannounced, both GET /plan and PATCH apply_plan must return 503 ui_placements_unavailable.
	planReq := httptest.NewRequest(http.MethodGet, assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation", nil)
	planReq.Header.Set(assistantwire.UIPlacementHubHeader, "example-hub")
	planW := httptest.NewRecorder()
	svc.ServeHTTP(planW, planReq)
	if planW.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /plan without catalog: status=%d, want 503 (body=%s)", planW.Code, planW.Body.String())
	}
	var errBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(planW.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("GET /plan body=%s, want code %q", planW.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}

	patchBytes, err := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    state.Layout.Owner,
		Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   state.Layout.Revision,
			PlanDigest: "digest-1",
			Scope:      "web:regular",
			Source:     &assistantwire.UIPlacementPlanSource{Kind: assistantwire.UIPlacementPlanSourceKindRecommendation},
			Selected:   []string{"core/conversation.header:core/conversation.tasks:visibility"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	patchReq := httptest.NewRequest(http.MethodPatch, assistantwire.UIPlacementsPath, bytes.NewReader(patchBytes))
	patchReq.Header.Set(assistantwire.UIPlacementHubHeader, "example-hub")
	patchW := httptest.NewRecorder()
	svc.ServeHTTP(patchW, patchReq)
	if patchW.Code != http.StatusServiceUnavailable {
		t.Fatalf("PATCH apply_plan without catalog: status=%d, want 503 (body=%s)", patchW.Code, patchW.Body.String())
	}
	if err := json.Unmarshal(patchW.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("PATCH apply_plan body=%s, want code %q", patchW.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}
}
