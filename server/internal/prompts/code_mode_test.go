package prompts

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestGoldenCodeModeGuidance(t *testing.T) {
	guidance := RenderCodeModeGuidance()
	// The instruction is short enough for a per-turn system layer, including
	// runtimes with conservative prompt-token packing.
	if len(guidance) > 800 {
		t.Fatalf("Code Mode guidance grew to %d bytes", len(guidance))
	}
	assertGoldenFile(t, filepath.Join("testdata", "code_mode_guidance.golden"), guidance)
	for _, policy := range []string{"", "supervision policy"} {
		with := WithCodeModeGuidance(policy)
		if base, enabled := SplitCodeModeGuidance(with); base != policy || !enabled {
			t.Fatalf("guidance did not preserve the existing policy: %q, %v", base, enabled)
		}
		if !SameRoleCodeModeRevision(policy, with) || !SameRoleCodeModeRevision(with, policy) || SameRoleCodeModeRevision(policy, policy) {
			t.Fatal("incorrect same-role revision decision")
		}
		if !SameRolePolicyRevision(policy, with, assistantwire.SupervisionRoleNone, assistantwire.SupervisionRoleNone) ||
			SameRolePolicyRevision(policy, with, assistantwire.SupervisionRoleNone, assistantwire.SupervisionRoleMain) ||
			SameRolePolicyRevision(policy, "different policy", assistantwire.SupervisionRoleNone, assistantwire.SupervisionRoleNone) {
			t.Fatal("Code Mode guidance changed the conversation's role semantics")
		}
	}
}
