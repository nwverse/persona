package journey

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCriterionVerificationNeverVerifiesVersionUnverifiedArtifact(t *testing.T) {
	unverified := []assistantwire.CriterionArtifact{{
		Kind:              assistantwire.CriterionArtifactKindPr,
		URL:               "https://github.com/example/demo/pull/42",
		VersionUnverified: true,
	}}
	for _, by := range []string{"supervisor:main", "judge", "owner"} {
		if got := CriterionVerification(assistantwire.TodoStoryCriterionMet, by, unverified); got != assistantwire.TodoStoryVerificationUnknown {
			t.Fatalf("CriterionVerification(met, %q, version_unverified) = %q, want unknown", by, got)
		}
	}
	pinned := []assistantwire.CriterionArtifact{{
		Kind:    assistantwire.CriterionArtifactKindPr,
		URL:     "https://github.com/example/demo/pull/42",
		HeadOid: "0123456789abcdef0123456789abcdef01234567",
	}}
	if got := CriterionVerification(assistantwire.TodoStoryCriterionMet, "supervisor:main", pinned); got != assistantwire.TodoStoryVerificationVerified {
		t.Fatalf("pinned PR criterion verification = %q, want verified", got)
	}
}
