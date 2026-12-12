package uiplacementsadapt_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func presentationCatalog() assistantwire.UIPlacementRecommendation {
	return assistantwire.UIPlacementRecommendation{
		Digest: "preview",
		Baseline: []assistantwire.UIPlacementBucket{{
			Scope: "global", RegionID: "core/actions", Variant: "dense",
			Entries: []assistantwire.UIPlacementEntry{{
				ID: "core/item", Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
				Visibility: "pinned", Slot: "bottom", Variant: "bar",
			}},
		}},
	}
}

func presentationOwner() assistantwire.UIPlacementOwnerRef {
	return assistantwire.UIPlacementOwnerRef{Kind: "hub_public", HubScope: "example-hub", ManagerID: "layout-manager"}
}

func patchLayout(t *testing.T, current uiplacementsadapt.Record, rec assistantwire.UIPlacementRecommendation, next assistantwire.UIPlacementRevision, operations ...assistantwire.UIPlacementOp) uiplacementsadapt.Record {
	t.Helper()
	var layout assistantwire.UIPlacementLayout
	if err := json.Unmarshal(current.Stored, &layout); err != nil {
		t.Fatal(err)
	}
	request := assistantwire.UIPlacementPatch{Owner: layout.Owner, Revision: layout.Revision, Operations: operations}
	updated, err := uiplacementsadapt.Patch(current, rec, request, next)
	if err != nil || updated.Receipt == nil || updated.Rejection != nil {
		t.Fatalf("patch: rejection %v, error %v", updated.Rejection, err)
	}
	return updated
}

func TestEntryPresentationInheritsEachLeafAcrossSheets(t *testing.T) {
	rec := presentationCatalog()
	baseline := append(rec.Baseline, assistantwire.UIPlacementBucket{
		Scope: "regular", RegionID: "core/actions", Entries: []assistantwire.UIPlacementEntry{{ID: "core/item", Variant: "ring"}},
	})
	current, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "first", baseline)
	if err != nil {
		t.Fatal(err)
	}
	var stored assistantwire.UIPlacementLayout
	if err := json.Unmarshal(current.Stored, &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Baseline, baseline) {
		t.Fatalf("initial baseline lost presentation: %s", current.Stored)
	}
	stored.Overrides = []assistantwire.UIPlacementBucket{{
		Scope: "web:regular", RegionID: "core/actions", Entries: []assistantwire.UIPlacementEntry{{ID: "core/item", Slot: "inline"}},
	}}
	current.Stored, err = json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	target := assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: "core/actions", ID: "core/item"}
	updated := patchLayout(t, current, rec, "second", assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: "more"})
	for _, sample := range []struct {
		scope      assistantwire.UIPlacementScope
		slot       assistantwire.UIPlacementSlotID
		variant    assistantwire.UIPlacementEntryVariantID
		visibility assistantwire.UIPlacementVisibility
	}{
		{"global", "bottom", "bar", "pinned"},
		{"regular", "bottom", "ring", "pinned"},
		{"web:regular", "inline", "ring", "more"},
	} {
		want := rec.Baseline[0].Entries[0]
		want.Slot, want.Variant, want.Visibility = sample.slot, sample.variant, sample.visibility
		projectionFixture{Scope: sample.scope, Projection: []assistantwire.UIPlacementBucket{{
			Scope: sample.scope, RegionID: target.RegionID, Variant: "dense", Entries: []assistantwire.UIPlacementEntry{want},
		}}}.check(t, updated, rec)
	}
	if entry := updated.Receipt.Layout.Overrides[0].Entries[0]; entry.Variant != "" || entry.Slot != "inline" {
		t.Fatalf("old write materialized or erased a leaf: %+v", entry)
	}
}
