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
