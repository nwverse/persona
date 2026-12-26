package uiplacementsadapt_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type stubReleasedSource map[assistantwire.UIPlacementHost][]assistantwire.UIPlacementResolvedBucket

func (s stubReleasedSource) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	return s[host]
}

func storedRecord(t *testing.T, layout assistantwire.UIPlacementLayout) uiplacementsadapt.Record {
	t.Helper()
	if layout.Baseline == nil {
		layout.Baseline = []assistantwire.UIPlacementBucket{}
	}
	if layout.Overrides == nil {
		layout.Overrides = []assistantwire.UIPlacementBucket{}
	}
	raw, err := json.Marshal(layout)
	if err != nil {
		t.Fatal(err)
	}
	return uiplacementsadapt.Record{Stored: raw, EntryPresentation: true, ComposerSlots: true}
}

func intPtr(v int) *int { return &v }

func TestReadResolvedWithSharedFixtureAndComposerSlotNegotiation(t *testing.T) {
	owner := assistantwire.UIPlacementOwnerRef{
		Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
		HubScope:  "example-hub",
		ManagerID: "layout-manager",
	}
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "r1", []assistantwire.UIPlacementBucket{})
	if err != nil {
		t.Fatal(err)
	}
	rec := assistantwire.UIPlacementRecommendation{Digest: "d1", Baseline: []assistantwire.UIPlacementBucket{}}

	if _, err := uiplacementsadapt.ReadResolved(row, rec, assistantwire.UIPlacementHostWeb, nil); err == nil {
		t.Fatal("expected error for nil released source")
	}
	if _, err := uiplacementsadapt.ReadResolved(row, rec, assistantwire.UIPlacementHost("desktop"), stubReleasedSource{}); err == nil {
		t.Fatal("expected error for invalid host")
	}

	legacy, err := uiplacementsadapt.Read(row, rec)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Resolved != nil {
		t.Fatalf("legacy Read unexpectedly populated Resolved: %+v", legacy.Resolved)
	}

	raw, err := os.ReadFile("../../../../../spec/fixtures/ui-placements/resolve.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name  string
			Input struct {
				Host assistantwire.UIPlacementHost `json:"host"`
			}
			Expected struct {
				Resolved []assistantwire.UIPlacementResolvedBucket `json:"resolved"`
			}
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	source := stubReleasedSource{}
	for _, tc := range fixture.Cases {
		if tc.Name != "other_hosts_resolved" {
			continue
		}
		source[tc.Input.Host] = tc.Expected.Resolved
		state, err := uiplacementsadapt.ReadResolved(row, rec, tc.Input.Host, source)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(state.Resolved, tc.Expected.Resolved) {
			t.Fatalf("resolved mismatch\ngot  %+v\nwant %+v", state.Resolved, tc.Expected.Resolved)
		}
	}

	composerCatalog := stubReleasedSource{
		assistantwire.UIPlacementHostWeb: {{
			Scope:     "web:regular",
			RegionID:  "core/composer.actions",
			CountRule: assistantwire.UIPlacementCountRuleOverflow,
			Entries: []assistantwire.UIPlacementResolvedEntry{
				{ID: "core/composer.open-attachments", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "in-composer-left", Source: assistantwire.UIPlacementResolvedSourceReleased},
				{ID: "core/composer.model", Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "in-composer-right", Source: assistantwire.UIPlacementResolvedSourceReleased},
			},
		}},
	}
	withoutComposerSlots := row
	withoutComposerSlots.EntryPresentation = true
	withoutComposerSlots.ComposerSlots = false
	downgraded, err := uiplacementsadapt.ReadResolved(withoutComposerSlots, rec, assistantwire.UIPlacementHostWeb, composerCatalog)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range downgraded.Resolved[0].Entries {
		if entry.Slot != "in-composer" {
			t.Fatalf("without composer_slots=1 expected legacy slot in-composer, got %q for %s", entry.Slot, entry.ID)
		}
	}

	withComposerSlots := withoutComposerSlots
	withComposerSlots.ComposerSlots = true
	canonical, err := uiplacementsadapt.ReadResolved(withComposerSlots, rec, assistantwire.UIPlacementHostWeb, composerCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if canonical.Resolved[0].Entries[0].Slot != "in-composer-left" || canonical.Resolved[0].Entries[1].Slot != "in-composer-right" {
		t.Fatalf("with composer_slots=1 expected canonical slots, got %+v", canonical.Resolved[0].Entries)
	}
}

func TestReadResolvedAllFormFactorsUnadoptedReleasedAndStyleOverrides(t *testing.T) {
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-1", ManagerID: "mgr-1"}
	region := assistantwire.UIPlacementRegionID("core/navigation.sidebar")
	a := assistantwire.UIPlacementID("core/navigation.new-chat")
	b := assistantwire.UIPlacementID("core/navigation.display-options")
	c := assistantwire.UIPlacementID("core/navigation.hidden-tool")

	source := stubReleasedSource{
		assistantwire.UIPlacementHostWeb: {
			{
				Scope:     "web:regular",
				RegionID:  region,
				CountRule: assistantwire.UIPlacementCountRuleOverflow,
				Limit:     intPtr(3),
				Variant:   "standard",
				Indent:    &assistantwire.UIPlacementIndent{HeadingUnits: intPtr(1), RowUnits: intPtr(2), Anchor: assistantwire.UIPlacementIndentAnchorDisclosure},
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: a, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "top", Variant: "full", Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: b, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: c, Visibility: assistantwire.UIPlacementVisibilityHidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     "web:compact",
				RegionID:  region,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: a, Visibility: assistantwire.UIPlacementVisibilityMore, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				// Foreign host bucket in source must be filtered out when resolving web.
				Scope:     "ios:compact",
				RegionID:  region,
				CountRule: assistantwire.UIPlacementCountRuleProtectedTotal,
				Limit:     intPtr(5),
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: a, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
	}

	// User only changed sidebar variant, explicit limit=0, and indent anchor without adopting entries.
	rec := storedRecord(t, assistantwire.UIPlacementLayout{
		Owner:    owner,
		Revision: "r1",
		Overrides: []assistantwire.UIPlacementBucket{{
			Scope:    "web:regular",
			RegionID: region,
			Limit:    intPtr(0),
			Variant:  "compact",
			Indent:   &assistantwire.UIPlacementIndent{Anchor: assistantwire.UIPlacementIndentAnchorDot},
		}},
	})

	// Changing recommendation visibility to hidden must not affect unadopted entries.
	recommendation := assistantwire.UIPlacementRecommendation{
		Digest: "d1",
		Baseline: []assistantwire.UIPlacementBucket{{
			Scope:    "global",
			RegionID: region,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: a, Binding: &assistantwire.UIPlacementBinding{Group: "nav", Hosts: []string{"web", "ios"}}, Visibility: assistantwire.UIPlacementVisibilityHidden},
				{ID: b, Binding: &assistantwire.UIPlacementBinding{Group: "nav", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityHidden},
			},
		}},
	}

	state, err := uiplacementsadapt.ReadResolved(rec, recommendation, assistantwire.UIPlacementHostWeb, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Resolved) != 2 {
		t.Fatalf("got %d buckets for web, want 2 (regular + compact, no ios)", len(state.Resolved))
	}
	reg := state.Resolved[0]
	if reg.Scope != "web:regular" || reg.CountRule != assistantwire.UIPlacementCountRuleOverflow || reg.Variant != "compact" || reg.Limit == nil || *reg.Limit != 0 {
		t.Fatalf("unexpected web:regular header: %+v", reg)
	}
	if reg.Indent == nil || *reg.Indent.HeadingUnits != 1 || *reg.Indent.RowUnits != 2 || reg.Indent.Anchor != assistantwire.UIPlacementIndentAnchorDot {
		t.Fatalf("indent did not overlay per-subfield: %+v", reg.Indent)
	}
	wantEntries := []assistantwire.UIPlacementResolvedEntry{
		{ID: a, Visibility: assistantwire.UIPlacementVisibilityPinned, Slot: "top", Variant: "full", Source: assistantwire.UIPlacementResolvedSourceReleased},
		{ID: b, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
		{ID: c, Visibility: assistantwire.UIPlacementVisibilityHidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
	}
	if !slices.Equal(reg.Entries, wantEntries) {
		t.Fatalf("web:regular entries = %+v, want %+v", reg.Entries, wantEntries)
	}
	if state.Resolved[1].Scope != "web:compact" || state.Resolved[1].CountRule != assistantwire.UIPlacementCountRuleNone || state.Resolved[1].Entries[0].Visibility != assistantwire.UIPlacementVisibilityMore {
		t.Fatalf("unexpected web:compact bucket: %+v", state.Resolved[1])
	}
}

func TestReadResolvedDormantUnboundChoicesUnknownAndOrderStability(t *testing.T) {
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-1", ManagerID: "mgr-1"}
	region := assistantwire.UIPlacementRegionID("core/agents.history-actions")
	a := assistantwire.UIPlacementID("core/agents.a")
	b := assistantwire.UIPlacementID("core/agents.b")
	c := assistantwire.UIPlacementID("core/agents.c")
	d := assistantwire.UIPlacementID("core/agents.d")
	unknown := assistantwire.UIPlacementID("core/agents.unknown")

	source := stubReleasedSource{
		assistantwire.UIPlacementHostWeb: {{
			Scope:     "web:regular",
			RegionID:  region,
			Mount:     "context_menu",
			CountRule: assistantwire.UIPlacementCountRuleOverflow,
			Entries: []assistantwire.UIPlacementResolvedEntry{
				{ID: a, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				{ID: b, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				{ID: c, Visibility: assistantwire.UIPlacementVisibilityMore, Source: assistantwire.UIPlacementResolvedSourceReleased},
				{ID: d, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
			},
		}},
	}
	recommendation := assistantwire.UIPlacementRecommendation{
		Digest: "d1",
		Baseline: []assistantwire.UIPlacementBucket{{
			Scope:    "global",
			RegionID: region,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: a, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
				{ID: b, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
				{ID: c, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web", "ios"}}, Visibility: assistantwire.UIPlacementVisibilityMore},
				{ID: d, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
			},
		}},
	}

	baseline := []assistantwire.UIPlacementBucket{{
		Scope:    "global",
		RegionID: region,
		Entries: []assistantwire.UIPlacementEntry{
			{ID: a, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityMore},
			{ID: c, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"ios"}}, Visibility: assistantwire.UIPlacementVisibilityHidden},
			{ID: d, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
		},
	}}

	// B has a dormant unbound override; C has an ios-only binding (dormant on web); unknown is unrecognized;
	// A has an empty cleared stub (stays adopted); D overrides visibility (inherits global web binding -> override).
	rec := storedRecord(t, assistantwire.UIPlacementLayout{
		Owner:    owner,
		Revision: "r1",
		Baseline: baseline,
		Overrides: []assistantwire.UIPlacementBucket{
			{
				Scope:    "global",
				RegionID: region,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: b, Visibility: assistantwire.UIPlacementVisibilityHidden, Slot: "bad", Variant: "bad"},
					{ID: c, Visibility: assistantwire.UIPlacementVisibilityHidden},
					{ID: unknown, Visibility: assistantwire.UIPlacementVisibilityPinned},
				},
			},
			{
				Scope:    "web:regular",
				RegionID: region,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: d, Visibility: assistantwire.UIPlacementVisibilityHidden},
					{ID: a},
				},
				Order: []assistantwire.UIPlacementID{d, unknown, b, c, a},
			},
		},
	})

	state, err := uiplacementsadapt.ReadResolved(rec, recommendation, assistantwire.UIPlacementHostWeb, source)
	if err != nil {
		t.Fatal(err)
	}
	want := []assistantwire.UIPlacementResolvedEntry{
		{ID: d, Visibility: assistantwire.UIPlacementVisibilityHidden, Source: assistantwire.UIPlacementResolvedSourceOverride},
		{ID: b, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
		{ID: c, Visibility: assistantwire.UIPlacementVisibilityMore, Source: assistantwire.UIPlacementResolvedSourceReleased},
		{ID: a, Visibility: assistantwire.UIPlacementVisibilityMore, Source: assistantwire.UIPlacementResolvedSourceAdopted},
	}
	if !slices.Equal(state.Resolved[0].Entries, want) {
		t.Fatalf("entries =\n%+v\nwant\n%+v", state.Resolved[0].Entries, want)
	}

	// Order override naming only dormant/unknown + one adopted entry must not shift any positions.
	dormantOnly := storedRecord(t, assistantwire.UIPlacementLayout{
		Owner:    owner,
		Revision: "r1",
		Baseline: baseline,
		Overrides: []assistantwire.UIPlacementBucket{{
			Scope:    "web:regular",
			RegionID: region,
			Entries:  []assistantwire.UIPlacementEntry{{ID: b, Visibility: assistantwire.UIPlacementVisibilityHidden}},
			Order:    []assistantwire.UIPlacementID{unknown, b, a},
		}},
	})
	stableState, err := uiplacementsadapt.ReadResolved(dormantOnly, recommendation, assistantwire.UIPlacementHostWeb, source)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []assistantwire.UIPlacementID{a, b, c, d}
	var gotIDs []assistantwire.UIPlacementID
	for _, entry := range stableState.Resolved[0].Entries {
		gotIDs = append(gotIDs, entry.ID)
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("dormant/unknown order shifted positions: got %v, want %v", gotIDs, wantIDs)
	}
}

func TestReadResolvedLaterScopedAdoptionAndOverrideChronologyDoNotReorder(t *testing.T) {
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-1", ManagerID: "mgr-1"}
	region := assistantwire.UIPlacementRegionID("core/conversation.header")
	a := assistantwire.UIPlacementID("core/conversation.a")
	b := assistantwire.UIPlacementID("core/conversation.b")
	c := assistantwire.UIPlacementID("core/conversation.c")

	source := stubReleasedSource{
		assistantwire.UIPlacementHostWeb: {{
			Scope:     "web:regular",
			RegionID:  region,
			CountRule: assistantwire.UIPlacementCountRuleOverflow,
			Entries: []assistantwire.UIPlacementResolvedEntry{
				{ID: a, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				{ID: b, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				{ID: c, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
			},
		}},
	}
	recommendation := assistantwire.UIPlacementRecommendation{
		Digest: "d1",
		Baseline: []assistantwire.UIPlacementBucket{{
			Scope:    "global",
			RegionID: region,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: a, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
				{ID: b, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
				{ID: c, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
			},
		}},
	}

	// Global baseline adopted A and C; web:regular later adopted B without reordering.
	// Overrides edited C before A (chronology only) and included an unknown future visibility on A.
	rec := storedRecord(t, assistantwire.UIPlacementLayout{
		Owner:    owner,
		Revision: "r1",
		Baseline: []assistantwire.UIPlacementBucket{
			{
				Scope:    "global",
				RegionID: region,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: a, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
					{ID: c, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityPinned},
				},
			},
			{
				Scope:    "web:regular",
				RegionID: region,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: b, Binding: &assistantwire.UIPlacementBinding{Group: "g", Hosts: []string{"web"}}, Visibility: assistantwire.UIPlacementVisibilityMore},
				},
			},
		},
		Overrides: []assistantwire.UIPlacementBucket{{
			Scope:    "web:regular",
			RegionID: region,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: c, Visibility: assistantwire.UIPlacementVisibilityHidden},
				{ID: a, Visibility: assistantwire.UIPlacementVisibility("future_vis")},
			},
		}},
	})

	state, err := uiplacementsadapt.ReadResolved(rec, recommendation, assistantwire.UIPlacementHostWeb, source)
	if err != nil {
		t.Fatal(err)
	}
	want := []assistantwire.UIPlacementResolvedEntry{
		{ID: a, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceAdopted},
		{ID: b, Visibility: assistantwire.UIPlacementVisibilityMore, Source: assistantwire.UIPlacementResolvedSourceAdopted},
		{ID: c, Visibility: assistantwire.UIPlacementVisibilityHidden, Source: assistantwire.UIPlacementResolvedSourceOverride},
	}
	if !slices.Equal(state.Resolved[0].Entries, want) {
		t.Fatalf("entries =\n%+v\nwant\n%+v", state.Resolved[0].Entries, want)
	}
}

func TestReadResolvedMultipleMountsAndAllCountRules(t *testing.T) {
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-1", ManagerID: "mgr-1"}
	region := assistantwire.UIPlacementRegionID("core/message.actions")
	copyID := assistantwire.UIPlacementID("core/message.copy")
	promoteID := assistantwire.UIPlacementID("core/message.promote-side-question")

	source := stubReleasedSource{
		assistantwire.UIPlacementHostIos: {
			{
				Scope:     "ios:compact",
				RegionID:  region,
				Mount:     "quick_actions",
				CountRule: assistantwire.UIPlacementCountRuleTruncate,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: copyID, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: promoteID, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     "ios:compact",
				RegionID:  region,
				Mount:     "context_menu",
				CountRule: assistantwire.UIPlacementCountRuleContent,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: copyID, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: promoteID, Visibility: assistantwire.UIPlacementVisibilityHidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
	}

	rec := storedRecord(t, assistantwire.UIPlacementLayout{Owner: owner, Revision: "r1"})
	recommendation := assistantwire.UIPlacementRecommendation{Digest: "d1", Baseline: []assistantwire.UIPlacementBucket{}}
	state, err := uiplacementsadapt.ReadResolved(rec, recommendation, assistantwire.UIPlacementHostIos, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Resolved) != 2 {
		t.Fatalf("got %d mounts, want 2", len(state.Resolved))
	}
	if state.Resolved[0].Mount != "quick_actions" || state.Resolved[0].CountRule != assistantwire.UIPlacementCountRuleTruncate || state.Resolved[0].Entries[1].Visibility != assistantwire.UIPlacementVisibilityPinned {
		t.Fatalf("unexpected quick_actions mount: %+v", state.Resolved[0])
	}
	if state.Resolved[1].Mount != "context_menu" || state.Resolved[1].CountRule != assistantwire.UIPlacementCountRuleContent || state.Resolved[1].Entries[1].Visibility != assistantwire.UIPlacementVisibilityHidden {
		t.Fatalf("unexpected context_menu mount: %+v", state.Resolved[1])
	}
}
