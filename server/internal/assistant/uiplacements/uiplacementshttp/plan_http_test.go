package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type testReleasedCatalogSource struct {
	byHost map[assistantwire.UIPlacementHost][]assistantwire.UIPlacementResolvedBucket
}

func newTestReleasedCatalogSource() testReleasedCatalogSource {
	return testReleasedCatalogSource{
		byHost: map[assistantwire.UIPlacementHost][]assistantwire.UIPlacementResolvedBucket{
			assistantwire.UIPlacementHostWeb: {
				{
					Scope:     "web:regular",
					RegionID:  ConversationHeader,
					CountRule: assistantwire.UIPlacementCountRuleOverflow,
					Limit:     new(4),
					Entries: []assistantwire.UIPlacementResolvedEntry{
						{ID: ConversationTasks, Visibility: pinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					},
				},
			},
		},
	}
}

func (s testReleasedCatalogSource) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	return s.byHost[host]
}

type testPlanCatalogSource struct{}

func newTestPlanCatalogSource() testPlanCatalogSource {
	return testPlanCatalogSource{}
}

func (testPlanCatalogSource) PresetGlobalEntries(id assistantwire.UIPlacementPresetID) []assistantwire.UIPlacementID {
	if id == CompactFocusPresetID {
		return []assistantwire.UIPlacementID{messageBackgroundActivity}
	}
	return nil
}

func (testPlanCatalogSource) ProtectedEntries() []assistantwire.UIPlacementTarget {
	return []assistantwire.UIPlacementTarget{{
		Scope:    "global",
		RegionID: ConversationHeader,
		ID:       "protected/header.more",
	}}
}

func (testPlanCatalogSource) VisibilityLockedEntries() []assistantwire.UIPlacementTarget {
	return []assistantwire.UIPlacementTarget{{
		Scope:    "global",
		RegionID: messageProcessBlocks,
		ID:       "core/message.answer-body",
	}}
}

func (testPlanCatalogSource) LegacyFoldTarget() *assistantwire.UIPlacementTarget {
	return &assistantwire.UIPlacementTarget{
		Scope:    "global",
		RegionID: messageProcessBlocks,
		ID:       messageBackgroundActivity,
	}
}

func TestPlanUnavailableWithoutCatalogSource(t *testing.T) {
	store := &platformtest.MemStore{}
	published := 0
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {
		published++
	}, UpgradeBaseline)

	// GET /plan must fail closed with 503 ui_placements_unavailable when no real catalog is injected.
	planResp := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation", "home-hub", "full", nil)
	if planResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /plan without catalog status = %d, want 503 (body: %s)", planResp.Code, planResp.Body.String())
	}
	var errBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(planResp.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("GET /plan without catalog body = %s, want %q", planResp.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}

	// PATCH apply_plan must also fail closed with 503 ui_placements_unavailable.
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "home-hub", "full", nil), http.StatusOK)
	body, _ := json.Marshal(assistantwire.UIPlacementPatch{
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
	patchResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", body)
	if patchResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("PATCH apply_plan without catalog status = %d, want 503 (body: %s)", patchResp.Code, patchResp.Body.String())
	}
	if err := json.Unmarshal(patchResp.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("PATCH apply_plan without catalog body = %s, want %q", patchResp.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}
	if published != 0 {
		t.Fatalf("unavailable apply_plan published %d invalidations", published)
	}

	// Partial wiring (only ReleasedCatalog or only PlanCatalogSource) must also fail closed with 503.
	for _, tc := range []struct {
		name string
		opt  RouteOption
	}{
		{name: "released-only", opt: WithReleasedCatalog(newTestReleasedCatalogSource())},
		{name: "plan-only", opt: WithPlanCatalogSource(newTestPlanCatalogSource())},
	} {
		partialMux := http.NewServeMux()
		Routes(muxBinder(partialMux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {
			published++
		}, UpgradeBaseline, tc.opt)
		partialPlan := uiPlacementRequest(partialMux, http.MethodGet,
			assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation", "home-hub", "full", nil)
		if partialPlan.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s GET /plan status = %d, want 503", tc.name, partialPlan.Code)
		}
		partialPatch := uiPlacementRequest(partialMux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", body)
		if partialPatch.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s PATCH apply_plan status = %d, want 503", tc.name, partialPatch.Code)
		}
	}
	if published != 0 {
		t.Fatalf("partial-wired apply_plan published %d invalidations", published)
	}
}

func TestPlanFailsClosedOnBackgroundFoldReadError(t *testing.T) {
	store := &platformtest.MemStore{}
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return false, errors.New("profile read failed") },
		func(context.Context, bool) error { return nil },
	)
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
		UpgradeBaseline, WithReleasedCatalog(newTestReleasedCatalogSource()), WithPlanCatalogSource(newTestPlanCatalogSource()), WithBackgroundActivityBridge(bridge))

	// GET /plan must fail closed with 503 rather than computing a plan missing the legacy fold input.
	planResp := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=preset&preset=compact_focus", "home-hub", "full", nil)
	if planResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /plan on Folded error status = %d, want 503 (body: %s)", planResp.Code, planResp.Body.String())
	}
	var errBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(planResp.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("GET /plan on Folded error body = %s, want %q", planResp.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}

	// PATCH apply_plan must equally fail closed with 503 on Folded error.
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "home-hub", "full", nil), http.StatusOK)
	body, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    state.Layout.Owner,
		Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   state.Layout.Revision,
			PlanDigest: "digest-1",
			Scope:      "web:regular",
			Source:     &assistantwire.UIPlacementPlanSource{Kind: assistantwire.UIPlacementPlanSourceKindPreset, PresetID: CompactFocusPresetID},
			Selected:   []string{"core/conversation.header::limit"},
		}},
	})
	patchResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", body)
	if patchResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("PATCH apply_plan on Folded error status = %d, want 503 (body: %s)", patchResp.Code, patchResp.Body.String())
	}
}

func TestPlanGetAndApplyPlanRecommendationFullCatalogCapacity(t *testing.T) {
	store := &platformtest.MemStore{}
	var events []assistantwire.UIPlacementInvalidation
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(_ context.Context, ev assistantwire.UIPlacementInvalidation) {
		events = append(events, ev)
	}, UpgradeBaseline, WithReleasedCatalog(newTestReleasedCatalogSource()), WithPlanCatalogSource(newTestPlanCatalogSource()))

	query := "?scope=web:regular&source=recommendation&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	planResp := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+query, "home-hub", "full", nil)
	plan := response[assistantwire.UIPlacementPlan](t, planResp, http.StatusOK)
	if plan.PlanDigest == "" || len(plan.Changes) == 0 {
		t.Fatalf("expected non-empty plan against real UpgradeBaseline catalog, got digest=%q changes=%d", plan.PlanDigest, len(plan.Changes))
	}

	selected := make([]string, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		selected = append(selected, change.Key)
	}
	patch := assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   selected,
		}},
	}
	body, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) >= assistantwire.UIPlacementBodyMax {
		t.Fatalf("full catalog apply_plan body = %d bytes, exceeds 64 KiB cap", len(body))
	}

	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	applyResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", body)
	receipt := response[assistantwire.UIPlacementReceipt](t, applyResp, http.StatusOK)
	if receipt.ProtectedUndo == nil || receipt.ProtectedUndo.Revision != receipt.Layout.Revision {
		t.Fatalf("expected protected undo bound to new revision, got %+v", receipt.ProtectedUndo)
	}
	if !slices.Equal(receipt.ProtectedUndo.Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("protected undo scopes = %v, want [web:regular]", receipt.ProtectedUndo.Scopes)
	}
	if len(events) != 1 || !slices.Equal(events[0].Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("expected single invalidation for [web:regular], got %+v", events)
	}

	// Verify stored record size including protected_undo stays well under 256 KiB.
	var stored json.RawMessage
	found, err := store.Setting(context.Background(), settingKey(plan.Owner), &stored)
	if err != nil || !found {
		t.Fatalf("read stored layout: found=%v err=%v", found, err)
	}
	if len(stored) >= maxRecordBytes {
		t.Fatalf("stored full catalog record with protected_undo = %d bytes, exceeds 256 KiB", len(stored))
	}

	// Re-plan after applying all changes must converge to zero non-order changes.
	afterPlanResp := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+query, "home-hub", "full", nil)
	afterPlan := response[assistantwire.UIPlacementPlan](t, afterPlanResp, http.StatusOK)
	for _, change := range afterPlan.Changes {
		if change.Leaf != assistantwire.UIPlacementLeafOrder {
			t.Fatalf("unexpected non-order change remained after full apply: %+v", change)
		}
	}

	// Single-slot undo restores the exact pre-plan revision content and clears protected_undo.
	undoBody, err := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: receipt.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
			Revision: receipt.Layout.Revision,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	undoResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", undoBody)
	undoReceipt := response[assistantwire.UIPlacementReceipt](t, undoResp, http.StatusOK)
	if undoReceipt.ProtectedUndo != nil {
		t.Fatalf("expected protected_undo cleared after undo, got %+v", undoReceipt.ProtectedUndo)
	}
	if len(events) != 2 || !slices.Equal(events[1].Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("expected undo invalidation for [web:regular], got %+v", events)
	}
}

func TestPlanCompactFocusWithBackgroundBridgeAndOutOfBandConflict(t *testing.T) {
	store := &platformtest.MemStore{}
	folded := false // expanded out-of-band so compact_focus must propose hidden at global
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return folded, nil },
		func(_ context.Context, next bool) error { folded = next; return nil },
	)
	var events []assistantwire.UIPlacementInvalidation
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(_ context.Context, ev assistantwire.UIPlacementInvalidation) {
		events = append(events, ev)
	}, nil, WithReleasedCatalog(newTestReleasedCatalogSource()), WithPlanCatalogSource(newTestPlanCatalogSource()), WithBackgroundActivityBridge(bridge))

	planURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=preset&preset=compact_focus"
	planResp := uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil)
	plan := response[assistantwire.UIPlacementPlan](t, planResp, http.StatusOK)

	var localKey, globalKey string
	for _, change := range plan.Changes {
		if change.WriteScope == "global" && change.ID == messageBackgroundActivity {
			globalKey = change.Key
			if change.Current == nil || change.Current.Visibility != pinned || change.Target.Visibility != hidden {
				t.Fatalf("unexpected background-activity change: %+v", change)
			}
		} else if change.WriteScope == "web:regular" && localKey == "" {
			localKey = change.Key
		}
	}
	if localKey == "" || globalKey == "" {
		t.Fatalf("expected both local and global changes in compact_focus plan, got local=%q global=%q", localKey, globalKey)
	}

	// Out-of-band flip of legacy fold invalidates the previewed plan_digest -> 409 plan_conflict.
	folded = true
	staleBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{localKey, globalKey},
		}},
	})
	conflictResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", staleBody)
	rej := response[assistantwire.UIPlacementRejection](t, conflictResp, http.StatusConflict)
	if rej.Code != assistantwire.UIPlacementRejectCodePlanConflict || !rej.Reread {
		t.Fatalf("expected plan_conflict with reread on legacy fold drift, got %+v", rej)
	}
	if len(events) != 0 {
		t.Fatalf("rejected apply_plan must publish no invalidations")
	}

	// Restore folded=false and apply ONLY localKey -> only [web:regular] invalidated, folded stays false.
	folded = false
	localBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{localKey},
		}},
	})
	localResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", localBody)
	localReceipt := response[assistantwire.UIPlacementReceipt](t, localResp, http.StatusOK)
	if folded {
		t.Fatalf("selecting only web:regular key must not flip global background fold")
	}
	if len(events) != 1 || !slices.Equal(events[0].Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("expected [web:regular] invalidation only, got %+v", events)
	}
	if localReceipt.ProtectedUndo == nil || localReceipt.ProtectedUndo.PresetID != CompactFocusPresetID {
		t.Fatalf("expected preset protected undo, got %+v", localReceipt.ProtectedUndo)
	}

	// Re-plan and apply the global background-activity change -> folded becomes true and [global] invalidated.
	plan2 := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	globalBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan2.Owner,
		Revision: plan2.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan2.Revision,
			PlanDigest: plan2.PlanDigest,
			Scope:      plan2.Scope,
			Source:     &plan2.Source,
			Selected:   []string{globalKey},
		}},
	})
	globalResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", globalBody)
	_ = response[assistantwire.UIPlacementReceipt](t, globalResp, http.StatusOK)
	if !folded {
		t.Fatalf("applying global compact_focus background-activity change must set folded=true")
	}
	if len(events) != 2 || !slices.Equal(events[1].Scopes, []assistantwire.UIPlacementScope{"global"}) {
		t.Fatalf("expected [global] invalidation, got %+v", events)
	}
}

func TestPlanHTTPNegotiatedViewIsolationAndRejections(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
		UpgradeBaseline, WithReleasedCatalog(newTestReleasedCatalogSource()), WithPlanCatalogSource(newTestPlanCatalogSource()))

	// Answer-only role is forbidden.
	forbidden := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation", "home-hub", "answer-only", nil)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("answer-only GET /plan status = %d, want 403", forbidden.Code)
	}

	// Malformed queries return 400.
	for _, badQuery := range []string{
		"",
		"?scope=web:regular",
		"?source=recommendation",
		"?scope=web:regular&source=recommendation&preset=compact_focus",
		"?scope=web:regular&source=preset",
		"?scope=web:regular&source=preset&preset=unknown_preset",
		"?scope=bad:scope:extra&source=recommendation",
		"?scope=global&source=recommendation",
		"?scope=compact&source=recommendation",
		"?scope=regular&source=recommendation",
		"?scope=desktop:regular&source=recommendation",
		"?scope=web:regular&source=recommendation&composer_slots=1",
		"?scope=web:regular&source=recommendation&resolved=web",
	} {
		w := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+badQuery, "home-hub", "full", nil)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("GET /plan%s status = %d, want 400", badQuery, w.Code)
		}
	}

	// Fetch plan under entry_presentation (without composer_slots), then try to apply it under composer_slots -> 409 plan_conflict.
	presURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=recommendation&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, presURL, "home-hub", "full", nil), http.StatusOK)
	body, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{plan.Changes[0].Key},
		}},
	})
	crossViewURL := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	crossResp := uiPlacementRequest(mux, http.MethodPatch, crossViewURL, "home-hub", "full", body)
	crossRej := response[assistantwire.UIPlacementRejection](t, crossResp, http.StatusConflict)
	if crossRej.Code != assistantwire.UIPlacementRejectCodePlanConflict || !crossRej.Reread {
		t.Fatalf("cross-view apply_plan rejection = %+v, want plan_conflict+reread", crossRej)
	}

	// Mixing apply_plan with another operation is rejected with 400 invalid_operation.
	limit := 2
	mixedBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{
			{
				Op:     assistantwire.UIPlacementOpSetLimit,
				Target: &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader},
				Limit:  &limit,
			},
			{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   plan.Revision,
				PlanDigest: plan.PlanDigest,
				Scope:      plan.Scope,
				Source:     &plan.Source,
				Selected:   []string{plan.Changes[0].Key},
			},
		},
	})
	mixedResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1, "home-hub", "full", mixedBody)
	mixedRej := response[assistantwire.UIPlacementRejection](t, mixedResp, http.StatusBadRequest)
	if mixedRej.Code != assistantwire.UIPlacementRejectCodeInvalidOperation || mixedRej.Reread {
		t.Fatalf("mixed apply_plan rejection = %+v, want invalid_operation without reread", mixedRej)
	}

	// Owner mismatch -> 403.
	wrongOwnerPatch := assistantwire.UIPlacementPatch{
		Owner: assistantwire.UIPlacementOwnerRef{
			Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "other-hub", ManagerID: "carrier",
		},
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{plan.Changes[0].Key},
		}},
	}
	wrongOwnerBody, _ := json.Marshal(wrongOwnerPatch)
	ownerResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1, "home-hub", "full", wrongOwnerBody)
	ownerRej := response[assistantwire.UIPlacementRejection](t, ownerResp, http.StatusForbidden)
	if ownerRej.Code != assistantwire.UIPlacementRejectCodeOwnerMismatch {
		t.Fatalf("wrong owner rejection = %+v", ownerRej)
	}

	// Oversized stored record (> 256 KiB with protected_undo) returns 413 and leaves stored row untouched.
	var stored map[string]any
	key := settingKey(plan.Owner)
	var rawBefore json.RawMessage
	if found, err := store.Setting(context.Background(), key, &rawBefore); err != nil || !found {
		t.Fatalf("read row: found=%v err=%v", found, err)
	}
	if err := json.Unmarshal(rawBefore, &stored); err != nil {
		t.Fatal(err)
	}
	stored["future_padding"] = strings.Repeat("x", 140<<10)
	paddedBytes, _ := json.Marshal(stored)
	_, err := store.UpdateSetting(context.Background(), key, func(json.RawMessage) (json.RawMessage, error) {
		return paddedBytes, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	planPadded := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, presURL, "home-hub", "full", nil), http.StatusOK)
	paddedPatch, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    planPadded.Owner,
		Revision: planPadded.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   planPadded.Revision,
			PlanDigest: planPadded.PlanDigest,
			Scope:      planPadded.Scope,
			Source:     &planPadded.Source,
			Selected:   []string{planPadded.Changes[0].Key},
		}},
	})
	tooLargeResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1, "home-hub", "full", paddedPatch)
	if tooLargeResp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized record status = %d, want 413", tooLargeResp.Code)
	}
	var rawAfter json.RawMessage
	_, _ = store.Setting(context.Background(), key, &rawAfter)
	if string(rawAfter) != string(paddedBytes) {
		t.Fatalf("413 must leave original stored record untouched")
	}
}

func TestPlanHTTPCompactFocusPostTakeoverTimelineChangesAndUndo(t *testing.T) {
	store := &platformtest.MemStore{}
	bridgeWriteCalls := 0
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return false, nil },
		func(context.Context, bool) error { bridgeWriteCalls++; return nil },
	)
	var events []assistantwire.UIPlacementInvalidation
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(_ context.Context, ev assistantwire.UIPlacementInvalidation) {
		events = append(events, ev)
	}, UpgradeBaseline, WithReleasedCatalog(newTestReleasedCatalogSource()), WithPlanCatalogSource(newTestPlanCatalogSource()), WithBackgroundActivityBridge(bridge))

	// Initialize public row, then adopt timeline via stored layout update with global override setting
	// supervision and patrol_followup to outside (while other legacy fold classes default to inside).
	query := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath+query, "home-hub", "full", nil), http.StatusOK)
	key := settingKey(state.Layout.Owner)
	var raw map[string]any
	var rawBytes json.RawMessage
	if found, err := store.Setting(context.Background(), key, &rawBytes); err != nil || !found {
		t.Fatalf("read stored row: found=%v err=%v", found, err)
	}
	if err := json.Unmarshal(rawBytes, &raw); err != nil {
		t.Fatal(err)
	}
	raw["timeline"] = map[string]any{
		"adopted":  true,
		"baseline": []any{},
		"overrides": []any{
			map[string]any{
				"scope": "global",
				"entries": []any{
					map[string]any{"class_id": "supervision", "position": "outside"},
					map[string]any{"class_id": "patrol_followup", "position": "outside"},
				},
			},
		},
	}
	updatedBytes, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateSetting(context.Background(), key, func(json.RawMessage) (json.RawMessage, error) {
		return updatedBytes, nil
	}); err != nil {
		t.Fatal(err)
	}

	planURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=preset&preset=compact_focus&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	for _, change := range plan.Changes {
		if change.ID == messageBackgroundActivity {
			t.Fatalf("post-takeover compact_focus must not emit legacy background-activity in changes: %+v", change)
		}
	}
	if len(plan.TimelineChanges) == 0 {
		t.Fatalf("expected non-empty timeline_changes after timeline adoption")
	}
	var supKey string
	for _, tc := range plan.TimelineChanges {
		if tc.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision {
			supKey = tc.Key
			if tc.WriteScope != "global" || tc.Current != assistantwire.UIPlacementTimelinePositionOutside || tc.Target != assistantwire.UIPlacementTimelinePositionInside || tc.State != assistantwire.UIPlacementPlanChangeStateOverrides {
				t.Fatalf("unexpected supervision timeline change: %+v", tc)
			}
		}
	}
	if supKey == "" || len(plan.Changes) == 0 {
		t.Fatalf("expected both region changes and supervision timeline change, got supKey=%q changes=%d", supKey, len(plan.Changes))
	}

	// Apply one region change and one timeline change atomically in a single apply_plan PATCH.
	patchBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{plan.Changes[0].Key, supKey},
		}},
	})
	receipt := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+query, "home-hub", "full", patchBody), http.StatusOK)
	if bridgeWriteCalls != 0 {
		t.Fatalf("post-takeover timeline_changes apply_plan must not invoke legacy backgroundActivity bridge, got %d calls", bridgeWriteCalls)
	}
	if receipt.ProtectedUndo == nil || receipt.ProtectedUndo.PresetID != CompactFocusPresetID {
		t.Fatalf("expected compact_focus protected_undo, got %+v", receipt.ProtectedUndo)
	}
	if len(events) != 1 || !slices.Contains(events[0].Scopes, "global") || !slices.Contains(events[0].Scopes, "web:regular") {
		t.Fatalf("expected single invalidation covering global and web:regular, got %+v", events)
	}

	// Verify supervision is now inside at global on re-read, and re-plan no longer proposes supervision.
	afterPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	for _, tc := range afterPlan.TimelineChanges {
		if tc.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision {
			t.Fatalf("supervision should be converged to inside after apply_plan, still got %+v", tc)
		}
	}

	// Single-slot undo restores both region layout and timeline overrides atomically.
	undoBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: receipt.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
			Revision: receipt.Layout.Revision,
		}},
	})
	undoReceipt := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+query, "home-hub", "full", undoBody), http.StatusOK)
	if undoReceipt.ProtectedUndo != nil {
		t.Fatalf("expected protected_undo cleared after undo, got %+v", undoReceipt.ProtectedUndo)
	}
	revertedPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	foundSupervisionAgain := false
	for _, tc := range revertedPlan.TimelineChanges {
		if tc.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision && tc.Current == assistantwire.UIPlacementTimelinePositionOutside {
			foundSupervisionAgain = true
		}
	}
	if !foundSupervisionAgain {
		t.Fatalf("undo_grouped_adoption must restore pre-plan timeline override for supervision, got %+v", revertedPlan.TimelineChanges)
	}
}
