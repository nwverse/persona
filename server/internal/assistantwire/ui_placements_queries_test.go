package assistantwire

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestValidUIPlacementOptionalQueries(t *testing.T) {
	for _, tc := range []struct {
		key   string
		valid func(url.Values) bool
	}{
		{UIPlacementTimelineQuery, ValidUIPlacementTimelineQuery},
		{UIPlacementComposerSlotsQuery, ValidUIPlacementComposerSlotsQuery},
	} {
		for _, query := range []url.Values{{}, {tc.key: {"1"}}} {
			if !tc.valid(query) {
				t.Errorf("%s rejected %q", tc.key, query)
			}
		}
		for _, query := range []url.Values{{tc.key: {""}}, {tc.key: {"0"}}, {tc.key: {"true"}}, {tc.key: {"1", "1"}}} {
			if tc.valid(query) {
				t.Errorf("%s accepted %q", tc.key, query)
			}
		}
	}
}

func TestValidUIPlacementResolvedQuery(t *testing.T) {
	if !ValidUIPlacementResolvedQuery(url.Values{}) {
		t.Fatal("empty query rejected")
	}
	for _, host := range UIPlacementHosts {
		if !ValidUIPlacementResolvedQuery(url.Values{UIPlacementResolvedQuery: {string(host)}}) {
			t.Errorf("valid host %q rejected", host)
		}
	}
	for _, query := range []url.Values{
		{UIPlacementResolvedQuery: {""}},
		{UIPlacementResolvedQuery: {"desktop"}},
		{UIPlacementResolvedQuery: {"web:regular"}},
		{UIPlacementResolvedQuery: {"web", "ios"}},
	} {
		if ValidUIPlacementResolvedQuery(query) {
			t.Errorf("invalid resolved query accepted: %q", query)
		}
	}
}

func TestUIPlacementCapabilitiesIncludesNegotiatedExtrasOnlyWhenPresent(t *testing.T) {
	all := []string{
		CapabilityUIPlacementsEntryPresentationV1, CapabilityUIPlacementsTimelineV1, CapabilityUIPlacementsComposerSlotsV1,
	}
	if got := UIPlacementCapabilities(all); len(got) != 4 {
		t.Fatalf("capabilities = %v", got)
	}
	if got := UIPlacementCapabilities(nil); len(got) != 1 || got[0] != CapabilityUIPlacementsV1 {
		t.Fatalf("base capabilities = %v", got)
	}
	// Unimplemented convergence capabilities are never advertised yet.
	future := append(slices.Clone(all),
		CapabilityUIPlacementsResolvedV1, CapabilityUIPlacementsPlanV1, CapabilityUIPlacementsTimelineV2)
	got := UIPlacementCapabilities(future)
	for _, unreleased := range []string{CapabilityUIPlacementsResolvedV1, CapabilityUIPlacementsPlanV1, CapabilityUIPlacementsTimelineV2} {
		if slices.Contains(got, unreleased) {
			t.Fatalf("unimplemented capability %q advertised in %v", unreleased, got)
		}
	}
}

func TestUIPlacementStateOmitsResolvedWhenUnset(t *testing.T) {
	data, err := json.Marshal(UIPlacementState{
		Effective: []UIPlacementBucket{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"resolved"`) {
		t.Fatalf("legacy state unexpectedly serialized resolved: %s", data)
	}
}
