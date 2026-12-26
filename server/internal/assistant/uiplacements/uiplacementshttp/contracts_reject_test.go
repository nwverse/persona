package uiplacementshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestUnimplementedContractOperationsAndResolvedQueryAreRejected(t *testing.T) {
	store := &platformtest.MemStore{}
	published := 0
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {
		published++
	}, nil)

	// Legacy GET succeeds and omits the unimplemented resolved field.
	initialResp := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		"home-hub", "full", nil)
	initial := response[assistantwire.UIPlacementState](t, initialResp, http.StatusOK)
	if bytes.Contains(initialResp.Body.Bytes(), []byte(`"resolved"`)) {
		t.Fatalf("legacy GET unexpectedly included resolved: %s", initialResp.Body.Bytes())
	}
	beforeBytes := append([]byte(nil), initialResp.Body.Bytes()...)

	// ?resolved=<host> is explicitly rejected before ui_placements_resolved_v1 is implemented.
	for _, path := range []string{
		assistantwire.UIPlacementsPath + "?resolved=web",
		assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web",
	} {
		w := uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil)
		got := response[assistantwire.UIPlacementRejection](t, w, http.StatusBadRequest)
		if got.Code != assistantwire.UIPlacementRejectCodeInvalidOperation || got.Reread {
			t.Fatalf("GET %s rejection = %+v, want invalid_operation without reread", path, got)
		}
	}

	// Without a real PlanCatalogSource injected, apply_plan fails closed with 503 ui_placements_unavailable;
	// take_over_timeline stays rejected before server implementation, alone or mixed.
	limit := 2
	cases := []struct {
		name       string
		ops        []assistantwire.UIPlacementOp
		wantStatus int
		wantCode   string
		wantReread bool
	}{
		{
			name: "apply_plan_only_without_catalog",
			ops: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   initial.Layout.Revision,
				PlanDigest: "digest-1",
				Scope:      "web:regular",
				Source:     &assistantwire.UIPlacementPlanSource{Kind: assistantwire.UIPlacementPlanSourceKindRecommendation},
				Selected:   []string{"core/conversation.header:core/conversation.tasks:visibility"},
			}},
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   assistantwire.CodeUIPlacementsUnavailable,
			wantReread: false,
		},
		{
			name: "apply_plan_mixed_with_valid_edit_without_catalog",
			ops: []assistantwire.UIPlacementOp{
				{
					Op:     assistantwire.UIPlacementOpSetLimit,
					Target: &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader},
					Limit:  &limit,
				},
				{
					Op:         assistantwire.UIPlacementOpApplyPlan,
					Revision:   initial.Layout.Revision,
					PlanDigest: "digest-1",
					Scope:      "web:regular",
					Source:     &assistantwire.UIPlacementPlanSource{Kind: assistantwire.UIPlacementPlanSourceKindPreset, PresetID: CompactFocusPresetID},
					Selected:   []string{"core/conversation.header::limit"},
				},
			},
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   assistantwire.CodeUIPlacementsUnavailable,
			wantReread: false,
		},
		{
			name: "take_over_timeline_only",
			ops: []assistantwire.UIPlacementOp{{
				Op:                   assistantwire.UIPlacementOpTakeOverTimeline,
				Revision:             initial.Layout.Revision,
				RecommendationDigest: initial.Recommendation.Digest,
				KeepInactiveChoices:  true,
			}},
			wantStatus: http.StatusBadRequest,
			wantCode:   string(assistantwire.UIPlacementRejectCodeUnknownOperation),
			wantReread: false,
		},
		{
			name: "take_over_timeline_followed_by_timeline_edit",
			ops: []assistantwire.UIPlacementOp{
				{
					Op:                   assistantwire.UIPlacementOpTakeOverTimeline,
					Revision:             initial.Layout.Revision,
					RecommendationDigest: initial.Recommendation.Digest,
				},
				{
					Op:       assistantwire.UIPlacementOpSetTimelinePosition,
					Scope:    "global",
					ClassID:  assistantwire.UIPlacementTimelineClassIDSupervision,
					Position: assistantwire.UIPlacementTimelinePositionOutside,
				},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   string(assistantwire.UIPlacementRejectCodeUnknownOperation),
			wantReread: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			patch := assistantwire.UIPlacementPatch{
				Owner:      initial.Layout.Owner,
				Revision:   initial.Layout.Revision,
				Operations: tc.ops,
			}
			body, err := json.Marshal(patch)
			if err != nil {
				t.Fatal(err)
			}
			w := uiPlacementRequest(mux, http.MethodPatch,
				assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1+"&timeline=1",
				"home-hub", "full", body)
			if w.Code != tc.wantStatus {
				t.Fatalf("PATCH %s status = %d, want %d (body: %s)", tc.name, w.Code, tc.wantStatus, w.Body.String())
			}
			var got struct {
				Code   string `json:"code"`
				Reread bool   `json:"reread"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode %s body %q: %v", tc.name, w.Body.String(), err)
			}
			if got.Code != tc.wantCode || got.Reread != tc.wantReread {
				t.Fatalf("PATCH %s rejection = %+v, want code=%q reread=%v", tc.name, got, tc.wantCode, tc.wantReread)
			}
		})
	}

	// Legacy confirm and clear_override reject the removed timeline_position leaf.
	for _, tc := range []struct {
		name string
		ops  []assistantwire.UIPlacementOp
	}{
		{
			name: "adopt_recommendation_timeline_position_leaf",
			ops: []assistantwire.UIPlacementOp{{
				Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
				Revision:             initial.Layout.Revision,
				RecommendationDigest: initial.Recommendation.Digest,
				Confirmed: []assistantwire.UIPlacementConfirmation{{
					Target: assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader},
					Leaf:   assistantwire.UIPlacementLeaf("timeline_position"),
				}},
			}},
		},
		{
			name: "clear_override_timeline_position_leaf",
			ops: []assistantwire.UIPlacementOp{{
				Op:     assistantwire.UIPlacementOpClearOverride,
				Target: &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader},
				Leaf:   assistantwire.UIPlacementLeaf("timeline_position"),
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if assistantwire.UIPlacementLeaf("timeline_position").Valid() {
				t.Fatal("timeline_position must not be a valid UIPlacementLeaf")
			}
			patch := assistantwire.UIPlacementPatch{
				Owner:      initial.Layout.Owner,
				Revision:   initial.Layout.Revision,
				Operations: tc.ops,
			}
			body, err := json.Marshal(patch)
			if err != nil {
				t.Fatal(err)
			}
			w := uiPlacementRequest(mux, http.MethodPatch,
				assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
				"home-hub", "full", body)
			got := response[assistantwire.UIPlacementRejection](t, w, http.StatusBadRequest)
			if got.Code != assistantwire.UIPlacementRejectCodeInvalidOperation || got.Reread {
				t.Fatalf("PATCH %s rejection = %+v, want invalid_operation without reread", tc.name, got)
			}
		})
	}

	if published != 0 {
		t.Fatalf("rejected operations published %d invalidations", published)
	}
	afterResp := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		"home-hub", "full", nil)
	if afterResp.Code != http.StatusOK || !bytes.Equal(beforeBytes, afterResp.Body.Bytes()) {
		t.Fatalf("legacy GET changed after rejected ops:\nbefore: %s\nafter:  %s", beforeBytes, afterResp.Body.Bytes())
	}
}
