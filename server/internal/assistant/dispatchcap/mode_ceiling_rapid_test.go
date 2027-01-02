package dispatchcap

import (
	"testing"

	"pgregory.net/rapid"
)

// ModeWithinCeiling is fail-closed and monotonic: every known mode fits its required ceiling, plan never needs more
// than readonly, bypassPermissions only fits full, and an unknown mode or ceiling is refused.
func TestRapidModeWithinCeilingInvariants(t *testing.T) {
	modes := []string{"plan", "default", "acceptEdits", "auto", "bypassPermissions"}
	ceilings := []string{"readonly", "workspace", "full"}
	rapid.Check(t, func(t *rapid.T) {
		mode := rapid.OneOf(rapid.SampledFrom(modes), rapid.String()).Draw(t, "mode")
		ceiling := rapid.OneOf(rapid.SampledFrom(ceilings), rapid.String()).Draw(t, "ceiling")

		_, modeKnown := PermissionModeRank(mode)
		ceilingRank := CeilingRank(ceiling)
		got := ModeWithinCeiling(mode, ceiling)

		if !modeKnown || ceilingRank < 0 {
			if got {
				t.Fatalf("unknown mode/ceiling must not fit: mode=%q ceiling=%q", mode, ceiling)
			}
			return
		}

		required := CeilingRank(ModeCeilingLevel(mode))
		want := required <= ceilingRank
		if got != want {
			t.Fatalf("ModeWithinCeiling(%q,%q)=%v, want %v", mode, ceiling, got, want)
		}

		// The explicit matrix stays fixed.
		switch mode {
		case "plan":
			if !got {
				t.Fatalf("plan must fit every known ceiling, got %q", ceiling)
			}
		case "bypassPermissions":
			if got != (ceilingRank == 2) {
				t.Fatalf("bypass fits only full, got mode=%q ceiling=%q result=%v", mode, ceiling, got)
			}
		default:
			if required != 1 {
				t.Fatalf("interactive mode %q must require workspace, got %q", mode, ModeCeilingLevel(mode))
			}
		}
	})
}
