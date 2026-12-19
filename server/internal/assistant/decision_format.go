package assistant

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
)

// Decision text primitives live in decisionformat; callers use that package directly.

// decisionHeadlineAndDetail resolves a decision ask's concise first-screen headline (<= 120 runes) and
// collapsible detail text for both new (Headline + EvidenceDetail) and legacy (Reason-only) records.
func decisionHeadlineAndDetail(a *acceptAsk) (headline, detail string) {
	if a == nil {
		return "", ""
	}
	if strings.TrimSpace(a.Headline) != "" {
		head, overflow := decisionformat.Split(a.Headline, decisionformat.HeadlineMaxRunes)
		return head, decisionformat.AppendDetail(overflow, a.EvidenceDetail)
	}
	head, overflow := decisionformat.Split(a.Reason, decisionformat.HeadlineMaxRunes)
	return head, decisionformat.AppendDetail(overflow, a.EvidenceDetail)
}

func decisionFullQuestion(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	return decisionformat.FullQuestion(a.Reason, a.Headline, a.EvidenceDetail)
}

var fullOptionLeadsToSlice = decisionformat.FullOptionLeadsToSlice

func fullOptionLeadsTo(a *acceptAsk, idx int) string {
	if a == nil {
		return ""
	}
	return fullOptionLeadsToSlice(a.Options, a.OptionLeadsFull, idx)
}

func hasOptionLeadsOverflow(a *acceptAsk) bool {
	return a != nil && decisionformat.HasOptionLeadsOverflow(a.OptionLeadsFull)
}

func fullDecisionOptions(a *acceptAsk) []DecisionOption {
	if a == nil {
		return nil
	}
	return decisionformat.FullDecisionOptions(a.Options, a.OptionLeadsFull)
}

func fullCostOfWaiting(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	return cmp.Or(a.CostOfWaitingFull, a.CostOfWaiting)
}
