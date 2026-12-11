package parkwatch

import (
	"fmt"
	"strings"
	"testing"
)

const incidentAlternation = "succeed|failed|killed|stopped|abort"

func TestValidateNewMatchRejectsRegexLookingText(t *testing.T) {
	for _, match := range []string{
		incidentAlternation,
		"^failed$",
		"fail(ed|ure)",
		"[failed]",
		"failed{2}",
		"failed?",
		"fail+",
		"fail.*",
		`fail\d`,
	} {
		_, _, _, err := ValidateNewMatch("box", "gh run list", "match", match, 0, 60, 30)
		if err == nil {
			t.Errorf("new match %q accepted", match)
			continue
		}
		if !strings.Contains(err.Error(), "literal substring") || !strings.Contains(err.Error(), "not a regex") ||
			!strings.Contains(err.Error(), fmt.Sprintf("%q", match)) || !strings.Contains(err.Error(), "exit_code") {
			t.Errorf("match %q error is not actionable: %v", match, err)
		}
	}
}

func TestValidateStoredMatchKeepsLegacyLiteralConditions(t *testing.T) {
	for _, match := range []string{incidentAlternation, "^failed$", `fail\d`} {
		if _, _, _, err := Validate("box", "gh run list", "match", match, 0, 60, 30); err != nil {
			t.Errorf("stored match %q rejected: %v", match, err)
		}
	}
	// The node matches bytes.Contains: the old whole value is one literal substring, not five alternatives.
	output := "build failed"
	if strings.Contains(output, incidentAlternation) {
		t.Fatal("whole incident value unexpectedly hit")
	}
	if !strings.Contains(output, "failed") {
		t.Fatal("exact status literal did not hit")
	}
}

func TestValidateNewMatchAcceptsOrdinaryLiteralPunctuation(t *testing.T) {
	for _, match := range []string{"failed", "v1.2.3", "path/to/result.txt", "build #42: failed", "failed, retrying", "ビルド失敗"} {
		if _, _, _, err := ValidateNewMatch("box", "gh run list", "match", match, 0, 60, 30); err != nil {
			t.Errorf("ordinary literal %q rejected: %v", match, err)
		}
	}
}
