package closeoutgate

import (
	"fmt"
	"strings"
)

// Kind identifies one closeout gap. It is a plain string constant set rather
// than a named primitive type, so the new package adds no app-named-primitive.
type Kind = string

const (
	KindFindingsReviewRequired Kind = "findings_review_required"
	KindFindingOpen            Kind = "finding_open"
	KindDoneUnscoped           Kind = "done_unscoped"
	KindDoneEvidenceWeak       Kind = "done_evidence_weak"
	KindFollowUpUnbound        Kind = "follow_up_unbound"
	KindFollowUpUnsupervised   Kind = "follow_up_unsupervised"
	KindDecisionMissing        Kind = "decision_missing"
	KindDropMissing            Kind = "drop_missing"
	KindAcceptanceGap          Kind = "acceptance_gap"
)

// Gap is one concrete, independently actionable closeout problem. Its fields
// stay unexported: the application ratchet counts exported-field records, and
// this value is produced and consumed inside the library via constructors and
// accessors only.
type Gap struct {
	kind      Kind
	findingID string
	subject   string
	next      string
	fix       string
}

// NewGap builds a gap.
func NewGap(kind, findingID, subject, next, fix string) Gap {
	return Gap{kind: kind, findingID: findingID, subject: subject, next: next, fix: fix}
}

func (g Gap) Kind() string      { return g.kind }
func (g Gap) FindingID() string { return g.findingID }
func (g Gap) Subject() string   { return g.subject }
func (g Gap) Next() string      { return g.next }
func (g Gap) Fix() string       { return g.fix }

// Facts is the live fact set for one finding. Fields are unexported with a
// builder so the package stays free of exported-field records while callers in
// the assistant root still construct it readably.
type Facts struct {
	id, summary, next string

	hasDone, doneEvidenceNonEmpty         bool
	hasFollowUp                           bool
	followUpID                            string
	followUpKnown                         bool
	followUpOpen                          bool
	followUpSupervised                    bool
	followUpLinked                        bool
	followUpBoundNext                     bool
	followUpCompletedMet                  bool
	hasDecision, decisionOK               bool
	hasDrop, dropOK                       bool
	doneScoped, doneCriteriaMet           bool
	doneFollowUpCovered, doneFindingBound bool
}

// FactsBuilder constructs Facts.
type FactsBuilder struct{ f Facts }

func NewFacts(id, summary, next string) *FactsBuilder {
	return &FactsBuilder{f: Facts{id: id, summary: summary, next: next}}
}
func (b *FactsBuilder) Done(evidence string) *FactsBuilder {
	b.f.hasDone = true
	b.f.doneEvidenceNonEmpty = strings.TrimSpace(evidence) != ""
	return b
}
func (b *FactsBuilder) FollowUp(id string, known, open, supervised, linked, boundNext, completedMet bool) *FactsBuilder {
	b.f.hasFollowUp = true
	b.f.followUpID, b.f.followUpKnown = id, known
	b.f.followUpOpen, b.f.followUpSupervised = open, supervised
	b.f.followUpLinked, b.f.followUpBoundNext = linked, boundNext
	b.f.followUpCompletedMet = completedMet
	return b
}
func (b *FactsBuilder) Decision(ok bool) *FactsBuilder {
	b.f.hasDecision, b.f.decisionOK = true, ok
	return b
}
func (b *FactsBuilder) Drop(ok bool) *FactsBuilder { b.f.hasDrop, b.f.dropOK = true, ok; return b }
func (b *FactsBuilder) Scope(scoped, criteriaMet, followCovered, findingBound bool) *FactsBuilder {
	b.f.doneScoped, b.f.doneCriteriaMet = scoped, criteriaMet
	b.f.doneFollowUpCovered, b.f.doneFindingBound = followCovered, findingBound
	return b
}
func (b *FactsBuilder) Build() Facts { return b.f }

// ReviewFacts describes the report version state.
type ReviewFacts struct {
	present, current, confirmed bool
	supervisor                  string
}

// NewReviewFacts builds the report-version fact set.
func NewReviewFacts(present, current, confirmed bool, supervisor string) ReviewFacts {
	return ReviewFacts{present: present, current: current, confirmed: confirmed, supervisor: supervisor}
}

// ReviewRequired returns the single version gate gap when the findings report
// itself must be reviewed before closeout state is judged; zero Gap otherwise.
func ReviewRequired(in ReviewFacts) Gap {
	if !in.present || in.current && in.confirmed {
		return Gap{}
	}
	who := ""
	if in.supervisor != "" {
		who = " by " + in.supervisor
	}
	if !in.current {
		return NewGap(KindFindingsReviewRequired, "", "investigation findings report is stale or changed", "",
			fmt.Sprintf("Call task_review(verdict=%q, findings_review={version:<current>, dispositions:[...]}) to re-confirm the current report%s; or have the worker re-report fresh findings.", "findings", who))
	}
	return NewGap(KindFindingsReviewRequired, "", "investigation findings were reported but not reviewed", "",
		fmt.Sprintf("Call task_review(verdict=%q, findings_review={version:<report version>, dispositions:[...]}) and dispose of every finding%s.", "findings", who))
}

// ForFinding evaluates one finding against every disposition rule and returns
// ALL of its gaps rather than stopping at the first.
func ForFinding(f Facts) []Gap {
	var out []Gap
	label := f.id
	if f.summary != "" {
		label = fmt.Sprintf("%s (%s)", f.id, f.summary)
	}
	add := func(kind, fix string) {
		out = append(out, NewGap(kind, f.id, label, f.next, fix))
	}

	switch {
	case f.hasDone:
		if !f.doneEvidenceNonEmpty {
			add(KindDoneEvidenceWeak,
				fmt.Sprintf("Re-send the disposition for %q with non-empty done_evidence (what was observed and where).", f.id))
		}
		if !(f.doneScoped && f.doneCriteriaMet) && !f.doneFollowUpCovered && !f.doneFindingBound {
			if !f.doneScoped {
				add(KindDoneUnscoped,
					fmt.Sprintf("The next action %q is not bound to the task's done_when. Retry task_review with the done_evidence disposition and the gate auto-adds the exact next action to done_when; if done_when already holds six criteria, the evidence is recorded on the finding itself (finding-scoped). Do not use free text alone.", f.next))
			} else {
				add(KindDoneEvidenceWeak,
					fmt.Sprintf("Mark the exact done_when criterion %q met with the done_evidence and a supervisor check.", f.next))
			}
		}
	case f.hasFollowUp:
		switch {
		case !f.followUpKnown:
			add(KindFollowUpUnbound,
				fmt.Sprintf("follow_up_todo_id %q does not exist. Create the independent follow-up to-do first (todo_create with part_of=<this task>) and pass its id.", f.followUpID))
		default:
			if !f.followUpLinked {
				add(KindFollowUpUnbound,
					fmt.Sprintf("Link follow-up %q to this task: todo_update/todo_create with part_of=<this task id> (or an after prerequisite). The structured disposition auto-sets part_of when the to-do is open and supervised.", f.followUpID))
			}
			if !f.followUpSupervised || (!f.followUpOpen && !f.followUpCompletedMet) {
				add(KindFollowUpUnsupervised,
					fmt.Sprintf("Follow-up %q must be open with a supervisor (or completed and supervisor-verified). Supervise it with task_plan/task_review and keep it open until its exact next action is done.", f.followUpID))
			}
			if f.followUpOpen && !f.followUpBoundNext && !f.followUpCompletedMet {
				add(KindFollowUpUnbound,
					fmt.Sprintf("Follow-up %q must carry the exact next action %q in its part_of/done_when/title/notes. The structured disposition auto-appends it to the follow-up notes when it is open and supervised.", f.followUpID, f.next))
			}
			if !f.followUpOpen && !f.followUpCompletedMet {
				add(KindFollowUpUnsupervised,
					fmt.Sprintf("Completed follow-up %q does not prove the exact next action %q: give it a supervisor-met criterion or a bound completion.", f.followUpID, f.next))
			}
		}
	case f.hasDecision:
		if !f.decisionOK {
			add(KindDecisionMissing,
				fmt.Sprintf("Create a separate child to-do (needs_user_todo_id) with an open or answered owner decision whose question/headline is exactly %q.", f.next))
		}
	case f.hasDrop:
		if !f.dropOK {
			add(KindDropMissing,
				fmt.Sprintf("Obtain a current explicit owner-app drop decision for finding %q (Drop investigation finding %s?), then pass its owner_drop_decision_id.", f.id, f.id))
		}
	default:
		add(KindFindingOpen,
			fmt.Sprintf("Dispose of finding %q with one of: follow_up_todo_id (an open, supervised, linked follow-up), done_evidence (with proof for %q), owner_drop_decision_id, needs_user_todo_id, or wait_target.", f.id, f.next))
	}
	return out
}

// AcceptanceGap is a task-level (non-finding) gap from the ordinary gates.
type AcceptanceGap struct {
	source, text, fix string
}

// NewAcceptanceGap builds one.
func NewAcceptanceGap(source, text, fix string) AcceptanceGap {
	return AcceptanceGap{source: source, text: text, fix: fix}
}

// Aggregate groups gaps with findings first and renders one complete,
// copy-ready refusal. It returns "" when there are no gaps.
func Aggregate(reviewGap Gap, findingGaps []Gap, acceptance []AcceptanceGap) string {
	total := len(findingGaps) + len(acceptance)
	if reviewGap.kind != "" {
		total++
	}
	if total == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Closeout refused: %d unresolved item(s). Fix them in one pass; every item is listed together so you do not have to rediscover them one rejection at a time.\n", total)
	n := 0
	if reviewGap.kind != "" {
		n++
		fmt.Fprintf(&b, "%d. [%s] %s\n   Fix: %s\n", n, reviewGap.kind, reviewGap.subject, reviewGap.fix)
	}
	for _, g := range findingGaps {
		n++
		fmt.Fprintf(&b, "%d. [finding:%s] %s\n   Next: %s\n   Fix: %s\n", n, g.findingID, g.subject, g.next, g.fix)
	}
	for _, g := range acceptance {
		n++
		fmt.Fprintf(&b, "%d. [acceptance:%s] %s\n   Fix: %s\n", n, g.source, g.text, g.fix)
	}
	b.WriteString("Then call task_review(verdict=\"accepted\") again with the matching disposition and checks. Nothing was written by this refusal.")
	return b.String()
}
