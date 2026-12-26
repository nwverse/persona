package uiplacementshttp

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type testReleasedCatalog map[assistantwire.UIPlacementHost][]assistantwire.UIPlacementResolvedBucket

func (c testReleasedCatalog) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	return c[host]
}

func TestResolvedReadHTTPValidationAndLiveEdits(t *testing.T) {
	store := &platformtest.MemStore{}
	limit3 := 3
	unadoptedEntry := assistantwire.UIPlacementID("core/conversation.unadopted-demo")
	catalog := testReleasedCatalog{
		assistantwire.UIPlacementHostWeb: {
			{
				Scope:     "web:regular",
				RegionID:  ConversationHeader,
				CountRule: assistantwire.UIPlacementCountRuleOverflow,
				Limit:     &limit3,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: ConversationTasks, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: unadoptedEntry, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: conversationFiles, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     "web:compact",
				RegionID:  ConversationHeader,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: ConversationTasks, Visibility: assistantwire.UIPlacementVisibilityMore, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
	}

	mux := http.NewServeMux()
	Routes(
		muxBinder(mux),
		"carrier",
		func() Store { return store },
		func(context.Context, assistantwire.UIPlacementInvalidation) {},
		nil,
		WithReleasedCatalog(catalog),
	)

	// Invalid requests must be rejected with 400 invalid_operation.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, assistantwire.UIPlacementsPath + "?resolved=web"},
		{http.MethodGet, assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=desktop"},
		{http.MethodGet, assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web&resolved=ios"},
		{http.MethodPatch, assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"},
		{http.MethodGet, "/api/v1/managers/carrier/navigation/placements?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"},
	} {
		w := uiPlacementRequest(mux, tc.method, tc.path, "home-hub", "full", nil)
		rej := response[assistantwire.UIPlacementRejection](t, w, http.StatusBadRequest)
		if rej.Code != assistantwire.UIPlacementRejectCodeInvalidOperation || rej.Reread {
			t.Fatalf("%s %s rejection = %+v, want invalid_operation", tc.method, tc.path, rej)
		}
	}

	// Legacy GET without resolved still omits the resolved field.
	legacyW := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		"home-hub", "full", nil)
	if legacyW.Code != http.StatusOK || bytes.Contains(legacyW.Body.Bytes(), []byte(`"resolved"`)) {
		t.Fatalf("legacy GET unexpected status=%d or included resolved", legacyW.Code)
	}

	// Valid resolved GET returns both web:regular and web:compact with unadopted entry kept as released.
	resolvedPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath, "home-hub", "full", nil), http.StatusOK)
	if len(state.Resolved) != 2 {
		t.Fatalf("got %d resolved buckets, want 2: %+v", len(state.Resolved), state.Resolved)
	}
	reg := state.Resolved[0]
	if reg.Scope != "web:regular" || reg.CountRule != assistantwire.UIPlacementCountRuleOverflow {
		t.Fatalf("unexpected regular bucket: %+v", reg)
	}
	if got := state.Resolved[1]; got.Scope != "web:compact" || got.CountRule != assistantwire.UIPlacementCountRuleNone {
		t.Fatalf("unexpected compact bucket: %+v", got)
	}
	foundUnadopted := false
	for _, entry := range reg.Entries {
		if entry.ID == unadoptedEntry {
			foundUnadopted = true
			if entry.Visibility != assistantwire.UIPlacementVisibilityPinned || entry.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Fatalf("unadopted entry = %+v, want pinned/released", entry)
			}
		}
	}
	if !foundUnadopted {
		t.Fatalf("unadopted entry %s missing from resolved: %+v", unadoptedEntry, reg.Entries)
	}

	// Apply an override (hide conversationFiles and move it before tasks) and verify resolved reflects
	// source="override" and keeps the unadopted entry at its original index.
	patch := encode(t, assistantwire.UIPlacementPatch{
		Owner:    state.Layout.Owner,
		Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{
			{
				Op:         assistantwire.UIPlacementOpSetVisibility,
				Target:     &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: conversationFiles},
				Visibility: assistantwire.UIPlacementVisibilityHidden,
			},
			{
				Op:       assistantwire.UIPlacementOpMoveBefore,
				Target:   &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: conversationFiles},
				BeforeID: ConversationTasks,
			},
		},
	})
	_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
		assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		"home-hub", "full", patch), http.StatusOK)

	after := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath, "home-hub", "full", nil), http.StatusOK)
	afterReg := after.Resolved[0]
	if len(afterReg.Entries) < 3 {
		t.Fatalf("unexpected resolved entries after edit: %+v", afterReg.Entries)
	}
	if afterReg.Entries[0].ID != conversationFiles || afterReg.Entries[0].Visibility != assistantwire.UIPlacementVisibilityHidden || afterReg.Entries[0].Source != assistantwire.UIPlacementResolvedSourceOverride {
		t.Fatalf("expected overridden files entry first, got %+v", afterReg.Entries[0])
	}
	if afterReg.Entries[1].ID != unadoptedEntry || afterReg.Entries[1].Source != assistantwire.UIPlacementResolvedSourceReleased {
		t.Fatalf("expected unadopted entry to stay fixed at index 1, got %+v", afterReg.Entries[1])
	}
	if afterReg.Entries[2].ID != ConversationTasks || afterReg.Entries[2].Source != assistantwire.UIPlacementResolvedSourceAdopted {
		t.Fatalf("expected adopted tasks entry at index 2, got %+v", afterReg.Entries[2])
	}

	// Capability must remain unadvertised until catalog task C is wired in.
	if caps := assistantwire.UIPlacementCapabilities([]string{
		assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		assistantwire.CapabilityUIPlacementsResolvedV1,
	}); slices.Contains(caps, assistantwire.CapabilityUIPlacementsResolvedV1) {
		t.Fatalf("ui_placements_resolved_v1 unexpectedly advertised in %v", caps)
	}
}

func findEffectiveEntry(buckets []assistantwire.UIPlacementBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID) (assistantwire.UIPlacementEntry, bool) {
	for _, b := range buckets {
		if b.Scope != scope || b.RegionID != region {
			continue
		}
		for _, e := range b.Entries {
			if e.ID == id {
				return e, true
			}
		}
	}
	return assistantwire.UIPlacementEntry{}, false
}

func findResolvedEntry(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID) (assistantwire.UIPlacementResolvedEntry, bool) {
	for _, b := range buckets {
		if b.Scope != scope || b.RegionID != region {
			continue
		}
		for _, e := range b.Entries {
			if e.ID == id {
				return e, true
			}
		}
	}
	return assistantwire.UIPlacementResolvedEntry{}, false
}

func TestResolvedBackgroundActivityReconciliation(t *testing.T) {
	catalog := testReleasedCatalog{
		assistantwire.UIPlacementHostWeb: {
			{
				Scope:     "web:regular",
				RegionID:  messageProcessBlocks,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: messageBackgroundActivity, Visibility: hidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     "web:compact",
				RegionID:  messageProcessBlocks,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: messageBackgroundActivity, Visibility: hidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
		assistantwire.UIPlacementHostIos: {
			{
				Scope:     "ios:compact",
				RegionID:  messageProcessBlocks,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: "core/message.other-block", Visibility: pinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
	}

	resolvedPath := func(host string) string {
		return assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=" + host
	}

	t.Run("unadopted_and_default_baseline_agree_when_switch_is_expanded", func(t *testing.T) {
		// 1) Unadopted layout (older baseline without core/message.background-activity) + expanded switch.
		folded := false
		storeUnadopted := &platformtest.MemStore{}
		muxUnadopted := http.NewServeMux()
		Routes(
			muxBinder(muxUnadopted),
			"carrier",
			func() Store { return storeUnadopted },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} },
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return folded, nil },
				func(context.Context, bool) error { return nil },
			)),
		)

		unadopted := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxUnadopted, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(unadopted.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != pinned || got.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("unadopted expanded resolved[%s] = (%+v, %v), want pinned/override", scope, got, ok)
			}
		}
		if ov, ok := findEffectiveEntry(unadopted.Layout.Overrides, "global", messageProcessBlocks, messageBackgroundActivity); !ok || ov.Visibility != pinned {
			t.Fatalf("expected synthesized global override pinned in layout.overrides, got (%+v, %v)", ov, ok)
		}

		// 2) Default fresh-Hub baseline (no user overrides) + expanded switch: effective and resolved both show pinned.
		storeDefault := &platformtest.MemStore{}
		muxDefault := http.NewServeMux()
		Routes(
			muxBinder(muxDefault),
			"carrier",
			func() Store { return storeDefault },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			nil,
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return folded, nil },
				func(context.Context, bool) error { return nil },
			)),
		)

		state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxDefault, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		effGlobal, ok := findEffectiveEntry(state.Effective, "global", messageProcessBlocks, messageBackgroundActivity)
		if !ok || effGlobal.Visibility != pinned {
			t.Fatalf("effective[global] = (%+v, %v), want pinned", effGlobal, ok)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(state.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != effGlobal.Visibility || got.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("resolved[%s] = (%+v, %v), want visibility=%s source=override", scope, got, ok, effGlobal.Visibility)
			}
		}

		// Absent entry in a host's resolved bucket (neither released nor adopted) must never be appended.
		iosState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxUnadopted, http.MethodGet, resolvedPath("ios"), "home-hub", "full", nil), http.StatusOK)
		if _, found := findResolvedEntry(iosState.Resolved, "ios:compact", messageProcessBlocks, messageBackgroundActivity); found {
			t.Fatalf("reconcile unexpectedly appended absent entry to ios resolved: %+v", iosState.Resolved)
		}
	})

	t.Run("folded_switch_leaves_unadopted_and_adopted_results_unchanged", func(t *testing.T) {
		storeNoBridge := &platformtest.MemStore{}
		muxNoBridge := http.NewServeMux()
		Routes(
			muxBinder(muxNoBridge),
			"carrier",
			func() Store { return storeNoBridge },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} },
			WithReleasedCatalog(catalog),
		)
		baselineResp := uiPlacementRequest(muxNoBridge, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil)
		baselineState := response[assistantwire.UIPlacementState](t, baselineResp, http.StatusOK)

		storeFolded := &platformtest.MemStore{}
		muxFolded := http.NewServeMux()
		Routes(
			muxBinder(muxFolded),
			"carrier",
			func() Store { return storeFolded },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} },
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return true, nil },
				func(context.Context, bool) error { return nil },
			)),
		)
		foldedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxFolded, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(foldedState.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			want, wantOK := findResolvedEntry(baselineState.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || !wantOK || got != want || got.Visibility != hidden || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Fatalf("folded unadopted resolved[%s] = %+v, want unchanged %+v", scope, got, want)
			}
		}
		if len(foldedState.Layout.Overrides) != 0 {
			t.Fatalf("folded unadopted read unexpectedly added overrides: %+v", foldedState.Layout.Overrides)
		}

		// Adopted baseline with folded switch keeps visibility=hidden and source=adopted.
		storeAdopted := &platformtest.MemStore{}
		muxAdopted := http.NewServeMux()
		Routes(
			muxBinder(muxAdopted),
			"carrier",
			func() Store { return storeAdopted },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			nil,
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return true, nil },
				func(context.Context, bool) error { return nil },
			)),
		)
		adoptedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxAdopted, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(adoptedState.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != hidden || got.Source != assistantwire.UIPlacementResolvedSourceAdopted {
				t.Fatalf("folded adopted resolved[%s] = (%+v, %v), want hidden/adopted", scope, got, ok)
			}
		}
	})

	t.Run("legacy_narrow_scope_override_disagreeing_with_switch_still_agrees", func(t *testing.T) {
		folded := false
		store := &platformtest.MemStore{}
		mux := http.NewServeMux()
		Routes(
			muxBinder(mux),
			"carrier",
			func() Store { return store },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			nil,
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return folded, nil },
				func(_ context.Context, next bool) error {
					folded = next
					return nil
				},
			)),
		)

		// Write a narrow-scope web:regular=pinned override (legacy shape).
		initial := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		patch := encode(t, assistantwire.UIPlacementPatch{
			Owner:    initial.Layout.Owner,
			Revision: initial.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpSetVisibility,
				Target:     &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
				Visibility: pinned,
			}},
		})
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
			"home-hub", "full", patch), http.StatusOK)

		// Case A: narrow override is pinned, canonical switch flips out-of-band to folded (hidden).
		folded = true
		afterFold := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		effReg, ok := findEffectiveEntry(afterFold.Effective, "web:regular", messageProcessBlocks, messageBackgroundActivity)
		if !ok || effReg.Visibility != hidden {
			t.Fatalf("effective[web:regular] after out-of-band fold = (%+v, %v), want hidden", effReg, ok)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(afterFold.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != effReg.Visibility {
				t.Fatalf("resolved[%s] after out-of-band fold = (%+v, %v), want visibility=%s", scope, got, ok, effReg.Visibility)
			}
		}

		// Case B: write a narrow web:regular=hidden override, then flip canonical switch out-of-band to expanded (pinned).
		patchHide := encode(t, assistantwire.UIPlacementPatch{
			Owner:    afterFold.Layout.Owner,
			Revision: afterFold.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpSetVisibility,
				Target:     &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
				Visibility: hidden,
			}},
		})
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
			"home-hub", "full", patchHide), http.StatusOK)

		folded = false
		afterExpand := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		effRegExp, ok := findEffectiveEntry(afterExpand.Effective, "web:regular", messageProcessBlocks, messageBackgroundActivity)
		if !ok || effRegExp.Visibility != pinned {
			t.Fatalf("effective[web:regular] after out-of-band expand = (%+v, %v), want pinned", effRegExp, ok)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(afterExpand.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != effRegExp.Visibility || got.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("resolved[%s] after out-of-band expand = (%+v, %v), want visibility=%s source=override", scope, got, ok, effRegExp.Visibility)
			}
		}
	})
}
