package integration_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestInboxStatus(t *testing.T) {
	done := time.Now()
	cases := []struct {
		name string
		it   record.InboxItem
		want string
	}{
		{"untriaged", record.InboxItem{}, record.StatusAction},
		{"fyi", record.InboxItem{Tier: record.TierFYI}, record.StatusFYI},
		{"noise", record.InboxItem{Tier: assistant.TierNoise, Handling: &assistantwire.InboxHandling{State: record.HandlingLooking}}, record.StatusNoise},
		{"looking", record.InboxItem{Tier: record.TierAction, Handling: &assistantwire.InboxHandling{State: record.HandlingLooking}}, record.StatusWorking},
		{"urgent looking", record.InboxItem{Tier: record.TierAction, Urgent: true, Handling: &assistantwire.InboxHandling{State: record.HandlingLooking}}, record.StatusAction},
		{"agent", record.InboxItem{Tier: record.TierAction, Handling: &assistantwire.InboxHandling{State: record.HandlingAgent}}, record.StatusWorking},
		{"waiting", record.InboxItem{Tier: record.TierAction, Urgent: true, Handling: &assistantwire.InboxHandling{State: record.HandlingWaiting}}, record.StatusWorking},
		{"urgent supervisor follow", record.InboxItem{Tier: record.TierAction, Urgent: true, Last: "one", ExternalRouteOf: "one", ExternalAsked: "event", Handling: &assistantwire.InboxHandling{State: record.HandlingWaiting}}, record.StatusAction},
		{"failed", record.InboxItem{Tier: record.TierAction, Handling: &assistantwire.InboxHandling{State: record.HandlingFailed}}, record.StatusAction},
		{"suggestion", record.InboxItem{Tier: record.TierAction, Handling: &assistantwire.InboxHandling{State: record.HandlingDone}, Suggestion: &record.InboxSuggestion{Kind: record.SuggestReply}}, record.StatusAction},
		{"conclusion", record.InboxItem{Tier: record.TierFYI, Handling: &assistantwire.InboxHandling{State: record.HandlingDone}, Suggestion: &record.InboxSuggestion{Kind: record.SuggestConclusion}}, record.StatusFYI},
		{"done", record.InboxItem{Tier: record.TierAction, DoneAt: &done}, ""},
	}
	for _, c := range cases {
		handlingState := ""
		hasHandling := c.it.Handling != nil
		if hasHandling {
			handlingState = c.it.Handling.State
		}
		open := c.it.DoneAt == nil && c.it.MergedInto == ""
		externalReview := c.it.Last != "" && c.it.ExternalRouteOf == c.it.Last && c.it.ExternalAsked != ""
		urgent := c.it.Urgent && (handlingState != record.HandlingWaiting || externalReview)
		hasSuggestion := c.it.Suggestion != nil
		suggestionKind := ""
		if hasSuggestion {
			suggestionKind = c.it.Suggestion.Kind
		}
		got := inboxcontext.ItemStatus(open, c.it.Tier, hasSuggestion, suggestionKind, hasHandling, handlingState, urgent)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
