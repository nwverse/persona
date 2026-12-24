package assistantwire

import (
	"slices"
	"testing"
)

func TestUIPlacementUsageRoutesAreClassified(t *testing.T) {
	routes := UIPlacementUsageRoutes()
	if len(routes) != 8 {
		t.Fatalf("usage routes = %d, want 8 (four verbs on public and private)", len(routes))
	}
	for _, pattern := range routes {
		if !IsUIPlacementUsageRoute(pattern) {
			t.Fatalf("usage route not classified: %q", pattern)
		}
		if !slices.Contains(Routes, pattern) {
			t.Fatalf("usage route not registered in Routes: %q", pattern)
		}
	}
	// The ordinary layout routes and unrelated routes must not be treated as usage, so the
	// capability gate never applies to them.
	for _, pattern := range []string{
		"GET " + UIPlacementsPath,
		"PATCH " + UIPlacementsPath,
		"GET " + PrivateUIPlacementsPath,
		"PATCH " + PrivateUIPlacementsPath,
		"GET /api/v1/navigation",
		"GET /api/v1/navigation/placements/usage-bogus",
	} {
		if IsUIPlacementUsageRoute(pattern) {
			t.Fatalf("non-usage route classified as usage: %q", pattern)
		}
	}
}

func TestUIPlacementUsageCapabilityGate(t *testing.T) {
	capable := []string{CapabilityUIPlacementsV1, CapabilityUIPlacementsUsageV1}
	withoutUsage := []string{CapabilityUIPlacementsV1}
	usagePattern := "GET " + UIPlacementsPath + "/usage"
	layoutPattern := "GET " + UIPlacementsPath

	// The Hub relay rejects a usage route unless the live Manager negotiated the independent
	// usage capability; ordinary layout routes keep their own gates.
	usageAllowed := func(pattern string, caps []string) bool {
		return !IsUIPlacementUsageRoute(pattern) || slices.Contains(caps, CapabilityUIPlacementsUsageV1)
	}
	if !usageAllowed(usagePattern, capable) {
		t.Fatal("usage route rejected for a capable Manager")
	}
	if usageAllowed(usagePattern, withoutUsage) {
		t.Fatal("usage route allowed without the usage capability")
	}
	if !usageAllowed(layoutPattern, withoutUsage) {
		t.Fatal("ordinary layout route must not require the usage capability")
	}
}
