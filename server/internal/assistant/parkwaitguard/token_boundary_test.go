package parkwaitguard

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestExternalJobTextRespectsLatinTokenBoundaries(t *testing.T) {
	internalProse := []struct {
		name string
		text string
	}{
		{"archive contains hive", "Wait until Monday to archive old workspace notes"},
		{"archived contains hive", "We archived the old threads; resume tomorrow morning"},
		{"sparked contains spark", "Follow up on the discussion sparked during standup tomorrow"},
		{"prefecture contains prefect", "Check the prefecture holiday calendar next week"},
		{"depending contains pending", "Review the build plan depending on tomorrow morning"},
		{"spending contains pending", "Revisit deployment spending next week"},
		{"bypass contains pass", "We can bypass the deploy tomorrow morning and revisit later"},
		{"password contains pass", "Rotate the release password tomorrow morning"},
	}
	for _, tc := range internalProse {
		t.Run(tc.name, func(t *testing.T) {
			if ExternalJobText(tc.text) {
				t.Fatalf("ExternalJobText(%q) = true, want false", tc.text)
			}
			if got := MisrouteRefusal("date", "date", "internal", tc.text, "internal follow-up", "supervisor resumes", false); got != "" {
				t.Fatalf("MisrouteRefusal(%q) = %q, want empty for internal delay", tc.text, got)
			}
		})
	}

	// Genuine external system mentions—including adjacent CJK or hyphen/dot punctuation—still match.
	genuineExternal := []string{
		"等Hive任务跑完再继续",
		"Wait for JIRA-7 to close",
		"Waiting for hive-job-42 to finish",
		"Blocked on github actions",
	}
	for _, text := range genuineExternal {
		if !ExternalJobText(text) {
			t.Fatalf("ExternalJobText(%q) = false, want true", text)
		}
	}
}

func TestAgentSupervisorWaitRefusalDoesNotMatchExternalMarkerSubstrings(t *testing.T) {
	// "discard" contains "card", "inaccessible" contains "access", "tissue" contains "issue",
	// and "emerge" contains "merge"; none are external workflow bindings.
	cases := []string{
		"Waiting for approval to discard old drafts",
		"Waiting for decision on wildcard naming",
		"Waiting for approval because the room is inaccessible",
	}
	for _, reason := range cases {
		if got := AgentSupervisorWaitRefusal(reason, "", ""); got == "" {
			t.Fatalf("AgentSupervisorWaitRefusal(%q) = empty, want refusal", reason)
		}
	}

	// Genuine external markers with punctuation/domain separators still exempt external workflows.
	if got := AgentSupervisorWaitRefusal("Waiting for approval on the owner confirmation card", "", ""); got != "" {
		t.Fatalf("owner card approval unexpectedly refused: %q", got)
	}
	if got := AgentSupervisorWaitRefusal("Waiting for approval on github.com/acme/widgets/pull/9", "", ""); got != "" {
		t.Fatalf("github.com PR approval unexpectedly refused: %q", got)
	}
}

func TestLatinTokenBoundaryProperty(t *testing.T) {
	latinStrong := []string{"hive", "spark", "flink", "yarn", "prefect", "jira", "oozie", "cicd"}
	rapid.Check(t, func(rt *rapid.T) {
		tok := rapid.SampledFrom(latinStrong).Draw(rt, "tok")
		prefix := rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[a-z]{0,4}`).Draw(rt, "suffix")
		embedded := prefix + tok + suffix
		// Avoid accidentally creating a multi-word strong system or job wait.
		sentence := "Revisit " + embedded + " tomorrow morning"
		if ExternalJobText(sentence) {
			rt.Fatalf("embedded Latin substring %q inside %q falsely matched ExternalJobText", tok, embedded)
		}
		standalone := "Check " + tok + "-123 tomorrow"
		if !ExternalJobText(standalone) {
			rt.Fatalf("standalone punctuated token %q inside %q failed to match ExternalJobText", tok, standalone)
		}

		// Bare approval with an embedded external marker substring must still be refused.
		marker := rapid.SampledFrom([]string{"card", "issue", "grant", "access", "build", "batch"}).Draw(rt, "marker")
		word := prefix + marker + suffix
		if strings.Contains(word, " ") {
			return
		}
		bare := "Waiting for approval about " + word
		if AgentSupervisorWaitRefusal(bare, "", "") == "" {
			rt.Fatalf("embedded external marker %q inside %q falsely suppressed bare-decision refusal", marker, word)
		}
	})
}
