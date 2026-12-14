package reworkescalation

import (
	"cmp"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// DeferredScopeLedgerError refuses an accepted review that defers scope without a review ledger. Pure move of the
// root helper so the root test line budget stays neutral under the OnlyShrinks ratchet.
func DeferredScopeLedgerError(ledger bool, deferredScope string) error {
	if !ledger && deferredScope != "" {
		return errors.New("accepted: deferred scope requires a review ledger. Ask the main conversation to review it or use accepted with user_check: true. Nothing was written.")
	}
	return nil
}

// ToPrompts maps review checks to the rework prompt's check shape. It is a pure move of the root's reworkChecks
// so the assistant root line budget stays neutral; ReviewCheck is an assistantwire alias.
func ToPrompts(list []assistantwire.ReviewCheck) []prompts.SuperviseCheck {
	out := make([]prompts.SuperviseCheck, 0, len(list))
	for _, c := range list {
		out = append(out, prompts.SuperviseCheck{Criterion: c.Criterion, Met: c.Met, Evidence: c.Evidence})
	}
	return out
}

// ReviewReply renders the acceptance-round reply from the note and checks. Pure move of the root reviewReply.
func ReviewReply(note string, checks []assistantwire.ReviewCheck) string {
	lines := []string{note}
	for _, c := range checks {
		lines = append(lines, c.Criterion+": "+c.Evidence)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// SupersededReason extracts the supervisor's natural-language reason when a review supersedes a pending
// needs_user decision. Pure move of the root reviewSupersededReason; verdict literals mirror the root review set.
func SupersededReason(verdict, reason, note, decisionReason string, checks []assistantwire.ReviewCheck) string {
	reason = strings.TrimSpace(reason)
	switch verdict {
	case "rework":
		if note != "" {
			return textfmt.Clip(textfmt.OneLine(note), 300)
		}
		for _, c := range checks {
			if !c.Met {
				if c.Evidence != "" {
					return textfmt.Clip(textfmt.OneLine(c.Criterion+": "+c.Evidence), 300)
				}
				return textfmt.Clip(textfmt.OneLine(c.Criterion), 300)
			}
		}
	case "needs_user":
		if s := cmp.Or(note, decisionReason, reason); s != "" {
			return textfmt.Clip(textfmt.OneLine(s), 300)
		}
	default:
		if s := cmp.Or(reason, note); s != "" {
			return textfmt.Clip(textfmt.OneLine(s), 300)
		}
	}
	return ""
}
