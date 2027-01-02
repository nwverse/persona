package permconfirm

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"pgregory.net/rapid"
)

// A mode change goes without an owner card exactly when the caller is unrestricted, the ceiling covers the requested
// mode, and the change does not raise a known current mode or its task's source is trusted.
func TestRapidDirectModeChangeAllowedInvariant(t *testing.T) {
	modes := []string{"", "unknown", "plan", "default", "acceptEdits", "auto", "bypassPermissions"}
	rapid.Check(t, func(t *rapid.T) {
		restricted := rapid.Bool().Draw(t, "restricted")
		ceiling := rapid.SampledFrom([]string{"", "unknown", "readonly", "workspace", "full"}).Draw(t, "ceiling")

		for _, current := range modes {
			for _, requested := range modes {
				for _, trusted := range []bool{false, true} {
					currentRank, known := dispatchcap.PermissionModeRank(current)
					requestedRank, _ := dispatchcap.PermissionModeRank(requested)
					raises := !known || requestedRank > currentRank
					want := !restricted && dispatchcap.ModeWithinCeiling(requested, ceiling) && (!raises || trusted)
					if got := DirectModeChangeAllowed(restricted, ceiling, current, requested, trusted); got != want {
						t.Fatalf("direct = %v, want %v (restricted=%v ceiling=%q current=%q requested=%q trusted=%v)",
							got, want, restricted, ceiling, current, requested, trusted)
					}
				}
			}
		}
	})
}
