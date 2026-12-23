package acceptgap

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Gap is one explicit unmet acceptance gap: a review check that is not met, or a
// structured Closeout Missing/Waiting line. Fields stay unexported with accessors so the
// package adds no exported-field record.
type Gap struct {
	text       string
	criterion  string
	evidence   string
	checkIndex int
	source     string
}

// Text is the gap wording checked against deferred scope and linked follow-up text.
func (g Gap) Text() string { return g.text }

// Criterion is the stable current done_when criterion matched to the gap, when one exists.
func (g Gap) Criterion() string { return g.criterion }

// Evidence is the check evidence recorded with an unmet criterion gap.
func (g Gap) Evidence() string { return g.evidence }

// CheckIndex is the one-based review check index that produced the gap; zero for a Closeout gap.
func (g Gap) CheckIndex() int { return g.checkIndex }

// Source names the structured field that produced the gap for refusal diagnostics.
func (g Gap) Source() string { return g.source }

// CriterionGap returns the gap for an explicitly unmet review check. Met: true check evidence
// wording is advisory only and never creates a gap here.
func CriterionGap(check assistantwire.ReviewCheck, index int, doneWhen []string) (Gap, bool) {
	if check.Met {
		return Gap{}, false
	}
	return Gap{
		text:       check.Criterion,
		criterion:  StableCriterion(check.Criterion, doneWhen),
		evidence:   check.Evidence,
		checkIndex: index + 1,
		source:     "unmet criterion",
	}, true
}

// CloseoutGaps returns structured gaps for one parsed Closeout's Missing and Waiting lines.
func CloseoutGaps(missing, waiting string) []Gap {
	var missingLines, waitingLines []string
	if missing != "" {
		missingLines = append(missingLines, missing)
	}
	if waiting != "" {
		waitingLines = append(waitingLines, waiting)
	}
	return CloseoutGapLines(missingLines, waitingLines)
}

// CloseoutGapLines returns one structured gap per non-empty Missing and Waiting line, in order.
// Repeated lines are distinct gaps: disposing of one never disposes of another.
func CloseoutGapLines(missing, waiting []string) []Gap {
	gaps := make([]Gap, 0, len(missing)+len(waiting))
	for _, line := range missing {
		if line != "" {
			gaps = append(gaps, Gap{text: line, source: "Closeout Missing"})
		}
	}
	for _, line := range waiting {
		if line != "" {
			gaps = append(gaps, Gap{text: line, source: "Closeout Waiting"})
		}
	}
	return gaps
}

// Disposition is the supervisor's deferred-scope, linked follow-up or covered-by hand-off.
// Fields stay unexported and are built through NewDisposition and With* methods.
type Disposition struct {
	scope         string
	followUpID    string
	followUpTitle string
	followUp      []string
	followUpKnown bool
	coveredBy     bool
	doneWhen      []string
}

// NewDisposition builds a gap disposition for checks evaluated against doneWhen.
func NewDisposition(doneWhen []string, scope, followUpID string) Disposition {
	return Disposition{scope: scope, followUpID: followUpID, doneWhen: doneWhen}
}

// WithFollowUp attaches the linked follow-up's title, notes and done_when criteria as coverage text.
func (d Disposition) WithFollowUp(title, notes string, criteria ...string) Disposition {
	d.followUpTitle = title
	d.followUp = FollowUpParts(title, notes, criteria...)
	d.followUpKnown = true
	return d
}

// WithCoveredBy records an open task that carries the remaining work as an explicit disposition.
func (d Disposition) WithCoveredBy(id string) Disposition {
	d.coveredBy = id != ""
	return d
}

// WithDoneWhen updates the current criteria the disposition resolves against.
func (d Disposition) WithDoneWhen(doneWhen []string) Disposition {
	d.doneWhen = doneWhen
	return d
}

// FollowUpID is the linked follow-up's to-do id, empty when none was named.
func (d Disposition) FollowUpID() string { return d.followUpID }

// FollowUpKnown reports whether a follow-up id was supplied and its coverage text attached.
func (d Disposition) FollowUpKnown() bool { return d.followUpKnown }

// Covers reports whether the disposition names gap through deferred scope, linked follow-up text
// or a registered covered-by task.
func (d Disposition) Covers(gap Gap) bool {
	if d.coveredBy {
		return true
	}
	parts := d.followUp
	if !d.followUpKnown {
		parts = nil
	}
	return CoversWithTitle(d.scope, d.followUpID, d.followUpTitle, parts, gap.text, gap.criterion)
}

// AcceptedGapError refuses a bare accepted while an explicit unmet criterion or a structured
// Closeout Missing/Waiting line lacks a recorded disposition.
func AcceptedGapError(checks []assistantwire.ReviewCheck, closeout []Gap, note, reason string, d Disposition, match func(text, gap string) bool) error {
	declineText := note + "\n" + reason
	var coveredCheckTexts []string
	for i, check := range checks {
		gap, ok := CriterionGap(check, i, d.doneWhen)
		if !ok {
			continue
		}
		if !d.Covers(gap) && !Declines(declineText, gap.text, gap.criterion, match) {
			return RefusalError(gap.source, gap.checkIndex, gap.text, gap.criterion)
		}
		coveredCheckTexts = append(coveredCheckTexts, gap.text, gap.criterion, gap.evidence)
	}
	for _, gap := range closeout {
		if d.Covers(gap) || BridgesCoveredGap(gap.text, coveredCheckTexts) || Declines(declineText, gap.text, gap.criterion, match) {
			continue
		}
		return RefusalError(gap.source, gap.checkIndex, gap.text, gap.criterion)
	}
	return nil
}

// CompleteCriteria returns a proof copy of checks where each unmet criterion with a recorded
// disposition is temporarily marked met for criteria-shape validation. The original audit is
// never replaced with this copy.
func CompleteCriteria(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, d Disposition, match func(text, gap string) bool) []assistantwire.ReviewCheck {
	proof := slices.Clone(checks)
	declineText := note + "\n" + reason
	for i, check := range proof {
		gap, unfinished := CriterionGap(check, i, doneWhen)
		if unfinished && (d.Covers(gap) || Declines(declineText, gap.text, gap.criterion, match)) {
			proof[i].Met = true
			proof[i].Evidence = "Explicit gap disposition recorded in the review"
		}
	}
	return proof
}
