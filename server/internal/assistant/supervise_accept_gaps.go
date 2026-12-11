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

// === Accept-landing guards: thin root wiring; rules in acceptlanding ===

func (s *Service) landingOn(ctx context.Context, which string) bool {
	v := s.settings(ctx)
	var p *bool
	switch which {
	case "goal":
		p = v.AcceptGoalLandingCheck
	case "followup":
		p = v.AcceptUnlandedFollowupRequired
	default:
		p = v.HandoffRequiresStructure
	}
	return p != nil && *p
}

// attributedTurnReportAndItems returns the attributed final closeout report and
// its turn items for the handoff guard. Mirrors acceptedGapError attribution.
func (s *Service) attributedTurnReportAndItems(ctx context.Context, t Todo) (string, []proto.Item) {
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		answer := ""
		if attributed {
			_, preview := turnread.Exchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if attributed {
			return deliveryCloseout(acceptanceReportLabels.Replace(answer)), items
		}
	}
	return "", nil
}

func (s *Service) landingFacts(t Todo, a taskReviewArgs, checks []ReviewCheck, report string, items []proto.Item, code bool) acceptlanding.ReviewFacts {
	brief, _ := s.committedBriefOfTodo(t.ID)
	links := make([]string, 0, len(a.Links))
	for _, l := range a.Links {
		links = append(links, l.URL)
	}
	return acceptlanding.ReviewFacts{TaskID: t.ID, Goal: brief.Goal, CompletionMode: brief.CompletionModeNow, TaskPRURL: t.PRURL, Link: a.Link, Links: links, Checks: checks, Note: a.Note, Reason: a.Reason, DeferredScope: a.DeferredScope, FollowUpTodoID: a.FollowUpTodoID, Report: report, TurnItems: items, CodeContext: code, PRURLPattern: ciPRURL.MatchString, OtherReviewLink: otherReviewLink, Clip: clip}
}

func (s *Service) acceptedGoalLandingError(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck) error {
	return acceptlanding.G1Refusal(s.landingFacts(t, a, checks, "", nil, false), s.landingOn(ctx, "goal"))
}

func (s *Service) acceptedUnlandedFollowupError(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck, report string) error {
	return acceptlanding.G2Refusal(s.landingFacts(t, a, checks, report, nil, s.taskHasCodeContext(t)), s.landingOn(ctx, "followup"))
}

func (s *Service) acceptedStructuredHandoffError(ctx context.Context, t Todo, a taskReviewArgs) error {
	report, items := s.attributedTurnReportAndItems(ctx, t)
	return acceptlanding.G3Refusal(s.landingFacts(t, a, nil, report, items, false), s.landingOn(ctx, "handoff"))
}

func (s *Service) taskHasCodeContext(t Todo) bool {
	brief, _ := s.committedBriefOfTodo(t.ID)
	if acceptlanding.CodeWorkPattern.MatchString(brief.Goal) {
		return true
	}
	if t.Supervision != nil {
		for _, c := range t.Supervision.Criteria {
			if acceptlanding.CodeWorkPattern.MatchString(c.Criterion) {
				return true
			}
		}
	}
	if strings.TrimSpace(t.PRURL) != "" || len(t.PRs) > 0 {
		return true
	}
	if repoPRs, _, _, _, err := s.todoLinkedDeliveryRefs(context.Background(), t.ID, t.PRURL); err == nil && len(repoPRs) > 0 {
		return true
	}
	return false
}

func (s *Service) attributedFinalReport(ctx context.Context, t Todo) string {
	report, _ := s.attributedTurnReportAndItems(ctx, t)
	return report
}

// acceptLandingGuards runs G1-G3 in order. Each is a no-op unless its setting is on.
func (s *Service) acceptLandingGuards(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck) error {
	if s.landingOn(ctx, "goal") {
		if err := acceptlanding.G1Refusal(s.landingFacts(t, a, checks, "", nil, false), true); err != nil {
			return err
		}
	}
	if s.landingOn(ctx, "followup") {
		report, _ := s.attributedTurnReportAndItems(ctx, t)
		if err := acceptlanding.G2Refusal(s.landingFacts(t, a, checks, report, nil, s.taskHasCodeContext(t)), true); err != nil {
			return err
		}
	}
	if s.landingOn(ctx, "handoff") {
		report, items := s.attributedTurnReportAndItems(ctx, t)
		if err := acceptlanding.G3Refusal(s.landingFacts(t, a, nil, report, items, false), true); err != nil {
			return err
		}
	}
	return nil
}
