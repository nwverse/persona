package taskapp

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// SameCriterion reports whether two criterion texts match after normalizing spacing.
func SameCriterion(got, want string) bool {
	return textfmt.OneLine(got) == textfmt.OneLine(want)
}

// selectorProblem is one independent selector validation failure and its correction hint.
type selectorProblem struct{ what, fix string }

// ResolveReviewChecks replaces selectors with the stored text before checks are applied or persisted.
// It reports whether a selector depended on the current list of criteria.
// Every independent selector error is reported together, so one corrected submission can pass; a single
// problem reads exactly as it always has. The checks slice is mutated only after every check validates.
func ResolveReviewChecks(doneWhen []string, checks []assistantwire.ReviewCheck) (bool, error) {
	problems := make([]selectorProblem, 0)
	// resolvedText[i] is the current criterion a selector on check i names; selected marks selector checks.
	resolvedText := make([]string, len(checks))
	selected := make([]bool, len(checks))
	resolved := map[string]bool{}
	for i, check := range checks {
		if check.Index != nil {
			index := *check.Index
			if index < 1 || index > len(doneWhen) {
				problems = append(problems, selectorProblem{
					what: fmt.Sprintf("check %d index %d is out of range for %d current done_when entries", i+1, index, len(doneWhen)),
					fix:  fmt.Sprintf("use a done_when index from 1 to %d", len(doneWhen)),
				})
				continue
			}
			selected[i], resolvedText[i] = true, doneWhen[index-1]
			resolved[textfmt.OneLine(resolvedText[i])] = false
			continue
		}
		criterion := textfmt.OneLine(check.Criterion)
		prefix, truncated := strings.CutSuffix(criterion, "…")
		if !truncated {
			prefix, truncated = strings.CutSuffix(criterion, "...")
		}
		if !truncated || slices.ContainsFunc(doneWhen, func(current string) bool {
			return SameCriterion(textfmt.Clip(textfmt.OneLine(check.Criterion), 200), current)
		}) {
			continue
		}
		prefix = strings.TrimSpace(prefix)
		if prefix == "" {
			problems = append(problems, selectorProblem{
				what: fmt.Sprintf("check %d criterion prefix is empty", i+1),
				fix:  "use the exact criterion text or its done_when index",
			})
			continue
		}
		match, matches := -1, 0
		for j, current := range doneWhen {
			if strings.HasPrefix(textfmt.OneLine(current), prefix) {
				match, matches = j, matches+1
			}
		}
		if matches > 1 {
			problems = append(problems, selectorProblem{
				what: fmt.Sprintf("check %d criterion prefix %q is ambiguous; use its done_when index", i+1, prefix),
			})
			continue
		}
		if match == -1 {
			problems = append(problems, selectorProblem{
				what: fmt.Sprintf("check %d criterion prefix %q matches no current done_when entry", i+1, prefix),
				fix:  "use the exact text of a current done_when entry or its done_when index",
			})
			continue
		}
		selected[i], resolvedText[i] = true, doneWhen[match]
		resolved[textfmt.OneLine(resolvedText[i])] = false
	}
	if len(problems) > 0 {
		return false, selectorProblemsError(problems)
	}
	if len(resolved) > 0 {
		// Duplicate detection depends on every selector resolving, so it runs only once the batch is valid.
		seen := map[string]bool{}
		var duplicates []string
		for i, check := range checks {
			criterion := textfmt.Clip(textfmt.OneLine(check.Criterion), 200)
			if selected[i] {
				criterion = textfmt.Clip(textfmt.OneLine(resolvedText[i]), 200)
			}
			if _, ok := resolved[criterion]; !ok {
				continue
			}
			if seen[criterion] {
				if !slices.Contains(duplicates, criterion) {
					duplicates = append(duplicates, criterion)
				}
				continue
			}
			seen[criterion] = true
		}
		if len(duplicates) > 0 {
			problems = make([]selectorProblem, 0, len(duplicates))
			for _, criterion := range duplicates {
				problems = append(problems, selectorProblem{
					what: fmt.Sprintf("current done_when %q has duplicate checks", criterion),
					fix:  "keep exactly one check for each criterion",
				})
			}
			return false, selectorProblemsError(problems)
		}
	}
	for i := range checks {
		if !selected[i] {
			continue
		}
		checks[i].Criterion = resolvedText[i]
		checks[i].Index = nil
	}
	return len(resolved) > 0, nil
}

// selectorProblemsError keeps the historical single-problem message and enumerates independent problems
// when a batch has more than one, so one corrected submission can pass.
func selectorProblemsError(problems []selectorProblem) error {
	if len(problems) == 1 {
		return fmt.Errorf("%s; nothing was written", problems[0].what)
	}
	parts := make([]string, len(problems))
	for i, p := range problems {
		if p.fix != "" {
			parts[i] = fmt.Sprintf("(%d) %s; %s", i+1, p.what, p.fix)
		} else {
			parts[i] = fmt.Sprintf("(%d) %s", i+1, p.what)
		}
	}
	return fmt.Errorf("review checks: %d problems, fix them all in one review: %s; nothing was written",
		len(problems), strings.Join(parts, "; "))
}

// ApplyReviewChecks records the checked criteria and preserves evidence outside the owner-returned scope.
func ApplyReviewChecks(doneWhen []string, criteria []db.TodoCriterion, checks []assistantwire.ReviewCheck, at time.Time, by string) []db.TodoCriterion {
	criteria = db.AlignTodoCriteria(doneWhen, criteria)
	pending := map[string]bool{}
	for _, c := range criteria {
		if c.ReturnPending {
			pending[c.Criterion] = true
		}
	}
	for _, check := range checks {
		for i, text := range doneWhen {
			if !SameCriterion(check.Criterion, text) {
				continue
			}
			if len(pending) > 0 && !pending[text] {
				break
			}
			state := "not_met"
			if check.Met {
				state = "met"
			}
			criteria[i] = db.TodoCriterion{Criterion: text, State: state, Evidence: check.Evidence, Artifacts: slices.Clone(check.Artifacts), At: &at, By: by, ReturnPending: pending[text], ReturnReason: criteria[i].ReturnReason}
			if len(check.Artifacts) > 0 {
				criteria[i].EvidenceAt = &at
			}
			break
		}
	}
	return criteria
}

// CompleteReviewCriteriaError refuses an ordinary acceptance whose checks do not prove every current criterion.
// Callers use it only for accepted/done reviews: cannot, cancelled, criteria-free tasks and the judge keep their rules.
// It names every problem at once, so one corrected review can pass; a single problem reads as it always has.
func CompleteReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck) error {
	if len(doneWhen) == 0 {
		return nil
	}
	const everyCriterion = "supply exactly one met check with non-empty evidence for every criterion"
	var problems []reviewCriteriaProblem
	add := func(what, next string) { problems = append(problems, reviewCriteriaProblem{what, next}) }
	matched := make([]int, len(doneWhen))
	for i, check := range checks {
		criterion := textfmt.Clip(textfmt.OneLine(check.Criterion), 200)
		at, matches := -1, 0
		for j, current := range doneWhen {
			if SameCriterion(criterion, current) {
				at, matches = j, matches+1
			}
		}
		switch {
		case matches == 0:
			add(fmt.Sprintf("check %d names unknown current done_when %q", i+1, criterion), "use the current criteria and exactly one met check with non-empty evidence for each")
		case matches > 1:
			add(fmt.Sprintf("check %d criterion %q matches more than one current done_when entry", i+1, criterion), "")
		case matched[at] != 0:
			add(fmt.Sprintf("current done_when %q has duplicate checks", doneWhen[at]), everyCriterion)
		case !check.Met:
			matched[at] = i + 1
			add(fmt.Sprintf("current done_when %q is not met", doneWhen[at]), "use rework for what is missing")
		case strings.TrimSpace(check.Evidence) == "" && len(check.Artifacts) == 0:
			matched[at] = i + 1
			add(fmt.Sprintf("current done_when %q needs non-empty evidence", doneWhen[at]), "")
		default:
			matched[at] = i + 1
		}
	}
	for i, current := range doneWhen {
		if matched[i] == 0 {
			add(fmt.Sprintf("current done_when %q has no check", current), everyCriterion)
		}
	}
	switch len(problems) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("accepted: %s; nothing was written", problems[0].full())
	}
	parts := make([]string, len(problems))
	for i, p := range problems {
		parts[i] = fmt.Sprintf("(%d) %s", i+1, p.what)
	}
	return fmt.Errorf("accepted: %d problems, fix them all in one review: %s; %s (an unmet criterion is rework, not accepted); nothing was written",
		len(problems), strings.Join(parts, "; "), everyCriterion)
}

// reviewCriteriaProblem is one reason an acceptance's checks fall short, and the next step when it is the only one.
type reviewCriteriaProblem struct{ what, next string }

func (p reviewCriteriaProblem) full() string {
	if p.next == "" {
		return p.what
	}
	return p.what + "; " + p.next
}

// ModelLedReviewCriteriaError relaxes 1:1 done_when repetition in model_led mode while still
// requiring non-empty acceptance proof (a non-empty note or at least one check with evidence).
// Uncovered done_when criteria remain visible via BriefResult.unsettled() audit records.
func ModelLedReviewCriteriaError(doneWhen []string, note string, checks []assistantwire.ReviewCheck) error {
	if len(doneWhen) == 0 {
		return nil
	}
	if strings.TrimSpace(note) != "" {
		return nil
	}
	for _, check := range checks {
		if strings.TrimSpace(check.Evidence) != "" || len(check.Artifacts) > 0 {
			return nil
		}
	}
	return fmt.Errorf("accepted: provide a non-empty note or at least one check with evidence; nothing was written")
}

// AllCriteriaEvidenced reports whether every acceptance criterion already has evidence (state "met"). An empty
// criterion set is not "all met": tasks without explicit criteria keep the historical sentinel recovery behavior.
// This mirrors placeholderEligibleTodo's stand-down guard so a sentinel placeholder on a fully-evidenced turn falls
// through to the done judge instead of forcing another recovery episode (#19627 ARK R4 P2).
func AllCriteriaEvidenced(criteria []db.TodoCriterion) bool {
	return len(criteria) > 0 && !slices.ContainsFunc(criteria, func(c db.TodoCriterion) bool { return c.State != "met" })
}

// CleanCriterionReports normalizes and validates worker-reported acceptance criterion updates.
func CleanCriterionReports(reports []assistantwire.CriterionReport, doneWhen []string) ([]assistantwire.CriterionReport, error) {
	if len(reports) > 0 && len(doneWhen) == 0 {
		return nil, fmt.Errorf(`criteria: number must be between 1 and 0 (this task has no done_when entries; omit "criteria" and put proof in "text" and "evidence")`)
	}
	out := make([]assistantwire.CriterionReport, 0, len(reports))
	seen := map[int]bool{}
	for i, r := range reports {
		if r.Number < 1 || r.Number > len(doneWhen) {
			return nil, fmt.Errorf(`criteria: number must be between 1 and %d (got %d at criteria[%d]); expected [{"number":1,"state":"met|not_met|pending","evidence":"..."}]`, len(doneWhen), r.Number, i)
		}
		if seen[r.Number] {
			return nil, fmt.Errorf("criteria: number %d appears twice; report each done_when entry at most once", r.Number)
		}
		seen[r.Number] = true
		r.State = assistantwire.CriterionReportState(strings.ToLower(strings.TrimSpace(string(r.State))))
		switch r.State {
		case "pending", "met", "not_met":
		default:
			return nil, fmt.Errorf(`criteria: state must be pending, met or not_met (got %q); expected [{"number":1,"state":"met","evidence":"..."}]`, r.State)
		}
		r.Evidence = textfmt.Clip(strings.TrimSpace(r.Evidence), 600)
		if r.State != "pending" && r.Evidence == "" && len(r.Artifacts) == 0 {
			return nil, fmt.Errorf(`criteria: number %d needs evidence (provide "evidence" or "artifacts" when state is %q)`, r.Number, r.State)
		}
		out = append(out, r)
	}
	return out, nil
}
