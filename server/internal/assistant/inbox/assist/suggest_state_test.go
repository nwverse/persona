package assist

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestAppendShallowLookupHintUsesStoredNormalizedKind(t *testing.T) {
	it := record.InboxItem{
		ResponseTier: assistantwire.ResponseTierAgentEligible,
		Suggestion:   &record.InboxSuggestion{Kind: record.SuggestAgent, Text: "Search the knowledge base and draft a reply"},
	}
	// The tool handler passes the raw parsed kind, which may carry padding.
	in := SuggestIn{Kind: " agent ", Text: "Search the knowledge base and draft a reply"}

	got := AppendShallowLookupHint("reply body", it, true, in, false)
	if !strings.Contains(got, "single knowledge-base") {
		t.Fatalf("expected hint for padded raw kind via stored kind, got %q", got)
	}

	// Without a stored suggestion the normalized raw kind still matches.
	it.Suggestion = nil
	got = AppendShallowLookupHint("reply body", it, true, in, false)
	if !strings.Contains(got, "single knowledge-base") {
		t.Fatalf("expected hint after trimming raw kind, got %q", got)
	}

	// A recap-only/reported-only call has an empty current kind while the ledger retains the old
	// agent proposal; the retained suggestion must not produce the hint.
	retained := record.InboxItem{
		ResponseTier: assistantwire.ResponseTierAgentEligible,
		Suggestion:   &record.InboxSuggestion{Kind: record.SuggestAgent, Text: "old agent instruction"},
	}
	got = AppendShallowLookupHint("reply body", retained, true, SuggestIn{Kind: "", Text: "recap"}, false)
	if got != "reply body" {
		t.Fatalf("empty current kind must not use the retained suggestion, got %q", got)
	}

	// Handed-off conversations do not get the fresh-start hint.
	got = AppendShallowLookupHint("reply body", it, true, in, true)
	if got != "reply body" {
		t.Fatalf("handoff must not append the hint, got %q", got)
	}

	// A deep instruction keeps the reply unchanged.
	in.Text = "Inspect production logs and the repository diff to find the regression"
	got = AppendShallowLookupHint("reply body", it, true, in, false)
	if got != "reply body" {
		t.Fatalf("deep instruction must not append the hint, got %q", got)
	}
}
