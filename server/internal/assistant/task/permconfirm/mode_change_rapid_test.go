package permconfirm

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"pgregory.net/rapid"
)

// A direct mode change is allowed only for an unrestricted caller inside the ceiling, and either lowers the mode or
// targets a Persona-started trusted session. The property checks both directions against the rank oracle.
func TestRapidDirectModeChangeAllowedInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ceiling := rapid.OneOf(rapid.SampledFrom([]string{"readonly", "workspace", "full"})).Draw(t, "ceiling")
		current := rapid.OneOf(rapid.SampledFrom([]string{"", "plan", "default", "acceptEdits", "auto", "bypassPermissions"})).Draw(t, "current")
		requested := rapid.OneOf(rapid.SampledFrom([]string{"plan", "default", "acceptEdits", "auto", "bypassPermissions"})).Draw(t, "requested")
		trusted := rapid.Bool().Draw(t, "trusted")

		got := DirectModeChangeAllowed(ceiling, current, requested, trusted)
		reqRank, reqKnown := dispatchcap.PermissionModeRank(requested)
		if !reqKnown || !dispatchcap.ModeWithinCeiling(requested, ceiling) {
			if got {
				t.Fatalf("unknown or over-ceiling requested mode must not be allowed: ceiling=%q requested=%q", ceiling, requested)
			}
			return
		}
		curRank, curKnown := dispatchcap.PermissionModeRank(current)
		lowering := curKnown && reqRank <= curRank
		want := lowering || trusted
		if got != want {
			t.Fatalf("allowed=%v want=%v (ceiling=%q current=%q requested=%q trusted=%v)", got, want, ceiling, current, requested, trusted)
		}
	})
}

// The caller gate is independent of the ceiling: any restriction blocks the change, and only the all-clear caller
// reaches the direct/ceiling decision.
func TestRapidModeChangeCallerGateInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		guest := rapid.Bool().Draw(t, "guest")
		waking := rapid.Bool().Draw(t, "waking")
		external := rapid.Bool().Draw(t, "external")
		tainted := rapid.Bool().Draw(t, "tainted")
		failed := rapid.Bool().Draw(t, "failed")

		wantRestricted := guest || waking || external || tainted || failed
		if got := ModeChangeCallerRestricted(guest, waking, external, tainted, failed); got != wantRestricted {
			t.Fatalf("restricted=%v want=%v", got, wantRestricted)
		}
		err := ModeChangeCallerError(guest, waking, external, tainted, failed)
		if wantRestricted && err == nil {
			t.Fatal("restricted caller must be refused with an error")
		}
		if !wantRestricted && err != nil {
			t.Fatalf("unrestricted caller must pass the caller gate: %v", err)
		}
	})
}
