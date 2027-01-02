package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSceneRequestStripsTurnProvenanceBeforeMemoryQuery(t *testing.T) {
	t.Run("leading context block", func(t *testing.T) {
		query := "<persona-context kind=\"context\">metadata</persona-context>\nwhat changed"
		got := NewScene("", "", nil, "").WithQuery(query).Request(false).Query
		if got != "what changed" {
			t.Fatalf("query = %q, want only the owner text", got)
		}
	})
	t.Run("supervision relay has no owner query", func(t *testing.T) {
		query := prompts.RelayMessageText("Review the pending task check", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-qa-1")
		got := NewScene("", "", nil, "").WithQuery(query).Request(false).Query
		if got != "" {
			t.Fatalf("query = %q, want no supervision text in memory search", got)
		}
	})
}

// An owner-pasted envelope (the author=user marker protects it) whose body itself starts with an
// A2A header is cleaned once to the owner's words. The trusted-index Scene must not classify that
// already-cleaned query a second time, or the valid recall is dropped with an empty query.
func TestSceneRequestKeepsOwnerTextAfterProvenanceCleaning(t *testing.T) {
	marker := "<persona-context kind=\"message-source\" title=\"\">\n" +
		"{\"author\":\"user\"}\n</persona-context>"
	raw := marker + "\nA2A task-42 answer\nPlease explain alpha-gateway."

	_, query := ApplyTurnProvenance(memrecall.SpaceOwnership{}, raw)
	if query == "" || !strings.Contains(query, "alpha-gateway") {
		t.Fatalf("first provenance clean must keep the owner body, got %q", query)
	}

	got := NewScene("", "", nil, "").WithCleanedQuery(query).Request(false).Query
	if got == "" || !strings.Contains(got, "alpha-gateway") {
		t.Fatalf("Request re-classified the cleaned owner query to %q", got)
	}

	// Without the out-of-band cleaned flag, a fresh Scene still runs the normal envelope check and
	// treats the markerless A2A-shaped body as a delivery (the reason the flag exists).
	reclassified := NewScene("", "", nil, "").WithQuery(query).Request(false).Query
	if reclassified != "" {
		t.Fatalf("unmarked query should be reclassified as an A2A delivery, got %q", reclassified)
	}
}
