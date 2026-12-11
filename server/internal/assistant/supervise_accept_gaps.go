package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The evidence-gap predicates live in the acceptlanding component package so
// the assistant root package keeps shrinking (archguard assistant-root). These
// thin aliases keep the existing root call sites and tests unchanged.
func acceptanceEvidenceHasGap(text string) bool { return acceptlanding.EvidenceHasGap(text) }

// Older agents used a translated Missing label. Normalize only whole field prefixes;
// deliveryCloseout still enforces a complete, final, unquoted report.
var acceptanceReportLabels = acceptlanding.ReportLabels

// acceptedGapError guards concrete unfinished-work signals even when model-led review
// accepts a short note. Dispositions are recorded in the review, not inferred from optimism.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason, scope, followUpID string) error {
	var gaps []string
	for _, check := range checks {
		if !check.Met {
			gaps = append(gaps, check.Criterion)
		} else if acceptanceEvidenceHasGap(check.Evidence) {
			gaps = append(gaps, check.Evidence)
		}
	}
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		// Apply the same task attribution as reportedTaskPR: a latest turn that
		// answers another request, a peer/side/injected exchange, or a reply older
		// than the link is not this task's report and cannot gate it. Unlike the PR
		// reader, re-fetch a clipped final report in full so a Missing/Waiting line
		// past the preview limit is still seen (ARK review #21629).
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		var answer string
		if attributed {
			_, preview := turnread.Exchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if !attributed {
			continue
		}
		if report := deliveryCloseout(acceptanceReportLabels.Replace(answer)); report != "" {
			if c, _, ok := closeout.Parse(report); ok {
				// An outstanding Closeout Waiting line is the same hand-off signal as
				// Missing: bare acceptance must name a disposition for it too (#21629).
				if c.Missing != "" {
					gaps = append(gaps, c.Missing)
				}
				if c.Waiting != "" {
					gaps = append(gaps, c.Waiting)
				}
			}
		}
	}
	// The existing write-boundary guard validates that this follow-up is open and linked.
	for _, gap := range gaps {
		if followUpID != "" && strings.Contains(strings.ToLower(oneLine(scope)), strings.ToLower(oneLine(gap))) {
			continue
		}
		if !reviewDeclinesGap(note+"\n"+reason, gap) {
			return fmt.Errorf("bare accepted refused: outstanding acceptance gap %q (criterion not met or evidence missing). Use rework, needs_user, deferred_scope with an open linked follow_up_todo_id, or record No follow-up: <exact gap>. <reason> in note. nothing was written", clip(gap, 300))
		}
	}
	return nil
}

// Require the named gap on the disposition line: a generic no-follow-up statement
// must not erase a different missing check. The rule lives in acceptlanding.
func reviewDeclinesGap(text, gap string) bool { return acceptlanding.DeclinesGap(text, gap) }

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason, scope, followUpID string) error {
	proof := slices.Clone(checks)
	for i, check := range proof {
		gap := check.Criterion
		unfinished := !check.Met
		if check.Met && acceptanceEvidenceHasGap(check.Evidence) {
			gap, unfinished = check.Evidence, true
		}
		if unfinished && (followUpID != "" && strings.Contains(strings.ToLower(oneLine(scope)), strings.ToLower(oneLine(gap))) || reviewDeclinesGap(note+"\n"+reason, gap)) {
			// Validate shape/coverage with the disposition as proof. Never persist this copy:
			// the original unmet check and its evidence remain in the review audit.
			proof[i].Met = true
			proof[i].Evidence = "Explicit gap disposition recorded in the review"
		}
	}
	return taskapp.CompleteReviewCriteriaError(doneWhen, proof)
}

// Accept-landing guards (G1 goal alignment, G2 unlanded follow-up, G3 structured
// handoff). Rules live in internal/assistant/acceptlanding; this is root wiring.
func (s *Service) landingOn(ctx context.Context, k string) bool {
	v := s.settings(ctx)
	p := map[string]*bool{"goal": v.AcceptGoalLandingCheck, "followup": v.AcceptUnlandedFollowupRequired, "handoff": v.HandoffRequiresStructure}[k]
	return p != nil && *p
}

func (s *Service) landingReportItems(ctx context.Context, t Todo) (string, []proto.Item) {
	for _, ag := range t.Agents {
		if ag.ReleasedAt != nil || ag.DismissedAt != nil {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, _, ok := s.attributedTaskTurn(c, t, ag)
		ans := ""
		if ok {
			_, prev := turnread.Exchange(items)
			ans = s.taskAnswer(c, ag.MachineID, ag.SessionID, items, prev)
		}
		cancel()
		if ok {
			return deliveryCloseout(acceptanceReportLabels.Replace(ans)), items
		}
	}
	return "", nil
}

func (s *Service) landingFacts(t Todo, a taskReviewArgs, checks []ReviewCheck, report string, items []proto.Item, code bool) acceptlanding.ReviewFacts {
	b, _ := s.committedBriefOfTodo(t.ID)
	links := make([]string, 0, len(a.Links))
	for _, l := range a.Links {
		links = append(links, l.URL)
	}
	return acceptlanding.ReviewFacts{TaskID: t.ID, Goal: b.Goal, CompletionMode: b.CompletionModeNow, TaskPRURL: t.PRURL, Link: a.Link, Links: links, Checks: checks, Note: a.Note, Reason: a.Reason, DeferredScope: a.DeferredScope, FollowUpTodoID: a.FollowUpTodoID, Report: report, TurnItems: items, CodeContext: code, PRURLPattern: ciPRURL.MatchString, OtherReviewLink: otherReviewLink, Clip: clip}
}

func (s *Service) landingCodeContext(t Todo) bool {
	b, _ := s.committedBriefOfTodo(t.ID)
	if acceptlanding.CodeWorkPattern.MatchString(b.Goal) {
		return true
	}
	for _, c := range t.SupervisionCriteria() {
		if acceptlanding.CodeWorkPattern.MatchString(c.Criterion) {
			return true
		}
	}
	return strings.TrimSpace(t.PRURL) != "" || len(t.PRs) > 0
}

func (t Todo) SupervisionCriteria() []db.TodoCriterion {
	if t.Supervision != nil {
		return t.Supervision.Criteria
	}
	return nil
}

func (s *Service) acceptLandingGuards(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck) error {
	if s.landingOn(ctx, "goal") {
		if err := acceptlanding.G1Refusal(s.landingFacts(t, a, checks, "", nil, false), true); err != nil {
			return err
		}
	}
	if s.landingOn(ctx, "followup") {
		rep, _ := s.landingReportItems(ctx, t)
		if err := acceptlanding.G2Refusal(s.landingFacts(t, a, checks, rep, nil, s.landingCodeContext(t)), true); err != nil {
			return err
		}
	}
	if s.landingOn(ctx, "handoff") {
		rep, items := s.landingReportItems(ctx, t)
		if err := acceptlanding.G3Refusal(s.landingFacts(t, a, nil, rep, items, false), true); err != nil {
			return err
		}
	}
	return nil
}
