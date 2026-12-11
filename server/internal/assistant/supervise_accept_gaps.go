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

// === Accept-landing guards wiring (G1/G2/G3; rules in internal/assistant/acceptlanding) ===
// Acceptance landing guards (#issue pending): the rule bodies live in the
// leaf component package internal/assistant/acceptlanding so the assistant root
// package keeps shrinking (archguard assistant-root). This file only supplies
// root-owned inputs (settings, brief, attribution, delivery refs) and turns
// rule outcomes into review errors.

func (s *Service) acceptGoalLandingCheckOn(ctx context.Context) bool {
	v := s.settings(ctx).AcceptGoalLandingCheck
	return v != nil && *v
}

func (s *Service) acceptUnlandedFollowupOn(ctx context.Context) bool {
	v := s.settings(ctx).AcceptUnlandedFollowupRequired
	return v != nil && *v
}

func (s *Service) handoffStructureRequiredOn(ctx context.Context) bool {
	v := s.settings(ctx).HandoffRequiresStructure
	return v != nil && *v
}

// reviewHasLandingEvidence reports whether the review already cites an external
// landing artifact (PR/review URL or pr/deploy criterion artifact). Merge/live
// state is still enforced by the delivery gate; this is existence only.
func reviewHasLandingEvidence(t Todo, link string, links []visualLink, checks []ReviewCheck) bool {
	if strings.TrimSpace(t.PRURL) != "" {
		return true
	}
	if link != "" && (ciPRURL.MatchString(link) || otherReviewLink(link)) {
		return true
	}
	for _, l := range links {
		u := strings.TrimSpace(l.URL)
		if u != "" && (ciPRURL.MatchString(u) || otherReviewLink(u)) {
			return true
		}
	}
	for _, c := range checks {
		for _, art := range c.Artifacts {
			switch art.Kind {
			case assistantwire.CriterionArtifactKindPr, assistantwire.CriterionArtifactKindDeploy:
				if strings.TrimSpace(art.URL) != "" || art.Build != "" {
					return true
				}
			}
		}
	}
	return false
}

// closeoutWeakArtifact reads the structured work report's Artifact fields and
// reports a local-only or draft/doc artifact with no merged/deployed claim.
func closeoutWeakArtifact(report string) (weak bool, phrase string) {
	if report == "" {
		return false, ""
	}
	c, artifacts, ok := closeout.Parse(report)
	if !ok {
		return false, ""
	}
	if c.Merged == proto.CloseoutYes || c.Deployed == proto.CloseoutYes {
		return false, ""
	}
	for _, art := range artifacts {
		if art.Kind == proto.WorkArtifactCommit || art.Kind == proto.WorkArtifactDoc || art.Kind == "branch" {
			return true, clip(string(art.Kind)+" "+art.Ref, 80)
		}
	}
	return false, ""
}

// attributedFinalReport reads the current attributed agent's final answer and
// returns its work report text when a closeout form is present.
func (s *Service) attributedFinalReport(ctx context.Context, t Todo) string {
	report, _ := s.attributedTurnReportAndItems(ctx, t)
	return report
}

// attributedTurnReportAndItems returns the attributed final closeout report and
// the turn items (used to verify structural handoff tool calls).
func (s *Service) attributedTurnReportAndItems(ctx context.Context, t Todo) (string, []proto.Item) {
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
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
			return report, items
		}
		return "", items
	}
	return "", nil
}

// acceptedGoalLandingError is G1. It refuses a bare accepted when the goal or
// completion mode demands landing and no external landing evidence or linked
// follow-up is present.
func (s *Service) acceptedGoalLandingError(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck) error {
	if !s.acceptGoalLandingCheckOn(ctx) {
		return nil
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	demand, phrase := acceptlanding.GoalDemand(brief.Goal, brief.CompletionModeNow)
	if !demand {
		return nil
	}
	if reviewHasLandingEvidence(t, a.Link, a.Links, checks) {
		return nil
	}
	if a.FollowUpTodoID != "" && a.DeferredScope != "" {
		// The write-boundary guard validates that the follow-up exists, is open
		// and linked; a named deferral is the "create a landing child" remedy.
		return nil
	}
	return fmt.Errorf("accepted refused: goal landing not evidenced — the brief goal requires landing (%q) but the delivery has no pull request, merge or deploy evidence (only a local branch/commit or report). A local commit does not meet this goal. Either create a landing child to-do under this task and pass its id as follow_up_todo_id with deferred_scope, use verdict=rework to push the branch and open/finish the PR, or use verdict=needs_user to ask the owner whether the landing goal is dropped or changed. Nothing was written", clip(phrase, 120))
}

// acceptedUnlandedFollowupError is G2. It refuses acceptance of a weak local /
// draft / proposal delivery unless a linked follow-up covers the remaining work.
func (s *Service) acceptedUnlandedFollowupError(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck, report string) error {
	if !s.acceptUnlandedFollowupOn(ctx) {
		return nil
	}
	if reviewHasLandingEvidence(t, a.Link, a.Links, checks) {
		return nil
	}
	if a.FollowUpTodoID != "" && a.DeferredScope != "" {
		return nil
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	codeContext := s.taskHasCodeContext(ctx, t, brief)
	if sig := acceptlanding.LocalOnlySignal(a.Note, a.Reason, report); sig != "" {
		return unlandedFollowupRefusal(t.ID, "local-only delivery ("+sig+")")
	}
	if weak, art := closeoutWeakArtifact(report); weak {
		return unlandedFollowupRefusal(t.ID, "weak closeout artifact ("+art+")")
	}
	if ok, phrase := acceptlanding.ProposalSignal(brief.Goal, a.Note, a.Reason, report, codeContext); ok {
		return unlandedFollowupRefusal(t.ID, "draft/proposal/report deliverable ("+phrase+")")
	}
	return nil
}

func unlandedFollowupRefusal(taskID, why string) error {
	return fmt.Errorf("accepted refused: unlanded delivery needs a follow-up — %s on task %s has no PR, merge or deploy evidence and no linked follow_up_todo_id. Create a landing child to-do (todo_create with part_of=%s or todo_split), then retry task_review with follow_up_todo_id and deferred_scope, use verdict=rework to finish pushing and opening the PR, or use verdict=needs_user to ask the owner. Nothing was written", why, taskID, taskID)
}

// acceptedStructuredHandoffError is G3. When the review prose or the attributed
// final report delegates the remaining closeout to the main/another
// conversation, bare accepted is refused unless the handoff is structural: a
// linked follow-up, a successful agent_transfer / todo_update transfer, or an
// agent_send handoff in the same turn.
func (s *Service) acceptedStructuredHandoffError(ctx context.Context, t Todo, a taskReviewArgs) error {
	if !s.handoffStructureRequiredOn(ctx) {
		return nil
	}
	if a.FollowUpTodoID != "" && a.DeferredScope != "" {
		return nil
	}
	report, items := s.attributedTurnReportAndItems(ctx, t)
	text := a.Note + "\n" + a.Reason + "\n" + report
	phrase := acceptlanding.HandoffPhrase(text)
	if phrase == "" {
		return nil
	}
	if acceptlanding.TurnHasStructuredHandoff(items) {
		return nil
	}
	return fmt.Errorf("accepted refused: cross-conversation handoff is only a chat statement (%q). Closeout responsibility must be handed over structurally: create a linked landing child to-do (todo_create with part_of=%s or todo_split) and pass it as follow_up_todo_id with deferred_scope, call agent_transfer or todo_update with transfer_supervision=true to move supervision to the receiving conversation, or use agent_send with a handoff object. A sentence such as \"the main conversation handles PR/CI\" does not create a to-do and the work can be dropped. Nothing was written", clip(phrase, 160), t.ID)
}

// taskHasCodeContext decides whether a task is code work for G2's proposal
// branch: repository/PR bindings, a code-like brief goal, or code-ish criteria.
func (s *Service) taskHasCodeContext(ctx context.Context, t Todo, brief TaskBrief) bool {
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
	if repoPRs, _, _, _, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL); err == nil && len(repoPRs) > 0 {
		return true
	}
	return false
}
