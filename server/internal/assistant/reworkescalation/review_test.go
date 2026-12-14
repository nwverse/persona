package reworkescalation

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDeferredScopeLedgerError(t *testing.T) {
	const scope = "Decide whether to repair existing affected work."
	if err := DeferredScopeLedgerError(false, scope); err == nil || !strings.Contains(err.Error(), "review ledger") {
		t.Fatalf("deferred scope without a ledger must be refused: %v", err)
	}
	if err := DeferredScopeLedgerError(true, scope); err != nil {
		t.Fatalf("recordable deferred scope was refused: %v", err)
	}
	if err := DeferredScopeLedgerError(false, ""); err != nil {
		t.Fatalf("ordinary legacy acceptance was refused: %v", err)
	}
}

func TestToPromptsMapsChecks(t *testing.T) {
	got := ToPrompts([]assistantwire.ReviewCheck{{Criterion: "c", Met: true, Evidence: "e"}})
	if len(got) != 1 || got[0].Criterion != "c" || !got[0].Met || got[0].Evidence != "e" {
		t.Fatalf("mapped %+v", got)
	}
}

func TestReviewReplyJoinsNoteAndChecks(t *testing.T) {
	got := ReviewReply("note", []assistantwire.ReviewCheck{{Criterion: "c", Evidence: "e"}})
	if got != "note\nc: e" {
		t.Fatalf("reply %q", got)
	}
}

func TestSupersededReasonPrefersNoteAndUnmetEvidence(t *testing.T) {
	if got := SupersededReason("rework", "", "the note", "", nil); got != "the note" {
		t.Fatalf("note: %q", got)
	}
	checks := []assistantwire.ReviewCheck{{Criterion: "fix it", Met: false, Evidence: "still red"}}
	if got := SupersededReason("rework", "", "", "", checks); got != "fix it: still red" {
		t.Fatalf("evidence: %q", got)
	}
	if got := SupersededReason("needs_user", "why", "", "decision", nil); got != "decision" {
		t.Fatalf("decision order: %q", got)
	}
	if got := SupersededReason("rework", "reason", "", "", []assistantwire.ReviewCheck{{Criterion: "ok", Met: true}}); got != "" {
		t.Fatalf("all met should be empty, got %q", got)
	}
	if strings.TrimSpace(SupersededReason("other", "  spaced reason  ", "", "", nil)) != "spaced reason" {
		t.Fatal("default reason trim")
	}
}
