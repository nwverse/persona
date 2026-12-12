package sharedelegation_test

// Tests that lived in the assistant root package although they test only this package's API (#7891).

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The card's summary, also the "Needs you" row's and the push's, leads with the Agent and how many secrets it asks for
// (the items are on the card), and says "an Agent" when it has no name yet, in every language.
func TestHandoffSummaryWithoutAnAgentName(t *testing.T) {
	for _, c := range []struct {
		count       int
		agent, want string
	}{
		{2, "Fix CI", "“Fix CI” needs 2 secrets on Box, for this run only. Approve on iPhone or the web."},
		{1, "Fix CI", "“Fix CI” needs a secret on Box, for this run only. Approve on iPhone or the web."},
		{2, " ", "An Agent needs 2 secrets on Box, for this run only. Approve on iPhone or the web."},
	} {
		if got := sharedelegation.HandoffSummary(i18n.En, c.count, c.agent, "Box"); got != c.want {
			t.Errorf("en %d %q: %q", c.count, c.agent, got)
		}
	}
	if got := sharedelegation.HandoffSummary(i18n.ZhHans, 2, "修发布的 CI", "MacBook"); !strings.HasPrefix(got, "「修发布的 CI」要 2 个密钥") {
		t.Errorf("zh-Hans: %q", got)
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		named, unnamed := sharedelegation.HandoffSummary(l, 2, "Fix CI", "Box"), sharedelegation.HandoffSummary(l, 2, "", "Box")
		if !strings.Contains(named, "Fix CI") || !strings.Contains(named, "2") || !strings.Contains(unnamed, "Box") ||
			!strings.Contains(unnamed, "Agent") || strings.Contains(unnamed, "“”") || strings.Contains(unnamed, "「」") || unnamed == named {
			t.Fatalf("%s: %q / %q", l, named, unnamed)
		}
	}
}
