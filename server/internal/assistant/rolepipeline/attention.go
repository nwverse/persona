package rolepipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ReceiptNudgeMax bounds the automatic reminders for one stage round that stopped without a receipt.
const ReceiptNudgeMax = 2

// applyAttention fills the authoritative display and attention fields of a projected summary: whether the task dock
// should show it, whether the owner must act, who is handling it, the plain-language reason, the recovery actions
// available to the owner, and raw diagnostic detail for a folded technical-details view.
func applyAttention(sum *assistantwire.RolePipelineSummary, p *assistantwire.RolePipeline, facts TaskFacts) {
	if sum == nil || p == nil {
		return
	}
	effective := sum.EffectiveState
	attention, handler := attentionOf(p, facts, effective)
	sum.AttentionState = attention
	required := attention == assistantwire.RolePipelineAttentionStateOwnerActionRequired
	sum.OwnerActionRequired = &required
	sum.Handler = handler
	visible := visibleInDock(p, effective)
	sum.VisibleInDock = &visible
	sum.SuggestedActions = suggestedActions(p, facts, effective)
	sum.HumanReason = humanReason(p, facts, effective)
	// Only controlled strings belong on compact rows, even for plain text with no path or flag.
	sum.LastFinding = ""
	switch effective {
	case assistantwire.RolePipelineEffectiveStateBlocked, assistantwire.RolePipelineEffectiveStateFailed,
		assistantwire.RolePipelineEffectiveStateInterrupted, assistantwire.RolePipelineEffectiveStateNeedsUser,
		assistantwire.RolePipelineEffectiveStateRework:
		sum.LastFinding = sum.HumanReason
	}
	sum.TechnicalDetail = technicalDetail(p, effective, facts)
}

func attentionOf(p *assistantwire.RolePipeline, facts TaskFacts, effective assistantwire.RolePipelineEffectiveState) (assistantwire.RolePipelineAttentionState, *assistantwire.RolePipelineHandler) {
	switch effective {
	case assistantwire.RolePipelineEffectiveStateCompleted,
		assistantwire.RolePipelineEffectiveStateCancelled,
		assistantwire.RolePipelineEffectiveStateClosed:
		return assistantwire.RolePipelineAttentionStateTerminal, nil
	}
	if handedOffActive(p) {
		switch effective {
		case assistantwire.RolePipelineEffectiveStateRunning,
			assistantwire.RolePipelineEffectiveStateRework,
			assistantwire.RolePipelineEffectiveStatePendingReview:
			return assistantwire.RolePipelineAttentionStateAutoProcessing, supervisorHandler(p, facts)
		}
	}
	switch effective {
	case assistantwire.RolePipelineEffectiveStateNeedsUser,
		assistantwire.RolePipelineEffectiveStateBlocked,
		assistantwire.RolePipelineEffectiveStateFailed,
		assistantwire.RolePipelineEffectiveStateInterrupted:
		return assistantwire.RolePipelineAttentionStateOwnerActionRequired, ownerHandler()
	case assistantwire.RolePipelineEffectiveStateReceiptMissing:
		if p.ReceiptNudge != nil && p.ReceiptNudge.Escalated {
			return assistantwire.RolePipelineAttentionStateOwnerActionRequired, ownerHandler()
		}
		return assistantwire.RolePipelineAttentionStateAutoProcessing, stageHandler(p)
	case assistantwire.RolePipelineEffectiveStatePendingReview:
		return assistantwire.RolePipelineAttentionStateAutoProcessing, supervisorHandler(p, facts)
	case assistantwire.RolePipelineEffectiveStateTaskWaiting:
		return assistantwire.RolePipelineAttentionStateAutoProcessing, &assistantwire.RolePipelineHandler{Kind: assistantwire.RolePipelineHandlerKindExternalWait}
	case assistantwire.RolePipelineEffectiveStateRunning,
		assistantwire.RolePipelineEffectiveStateRework,
		assistantwire.RolePipelineEffectiveStateReady,
		assistantwire.RolePipelineEffectiveStateUsageLimit:
		return assistantwire.RolePipelineAttentionStateAutoProcessing, stageHandler(p)
	default:
		return assistantwire.RolePipelineAttentionStateOwnerActionRequired, ownerHandler()
	}
}

func ownerHandler() *assistantwire.RolePipelineHandler {
	return &assistantwire.RolePipelineHandler{Kind: assistantwire.RolePipelineHandlerKindOwner}
}

func supervisorHandler(p *assistantwire.RolePipeline, facts TaskFacts) *assistantwire.RolePipelineHandler {
	return &assistantwire.RolePipelineHandler{Kind: assistantwire.RolePipelineHandlerKindSupervisor,
		SessionID: cmpOr(p.Supervisor, facts.SupervisorSession)}
}

func stageHandler(p *assistantwire.RolePipeline) *assistantwire.RolePipelineHandler {
	h := &assistantwire.RolePipelineHandler{Kind: assistantwire.RolePipelineHandlerKindStageAgent}
	if p.Current >= 0 && p.Current < len(p.Stages) {
		h.Role = p.Stages[p.Current].Role
	}
	if ss, ok := StageSessionFor(p, p.Current); ok {
		h.MachineID, h.SessionID = string(ss.MachineID), string(ss.SessionID)
	}
	if n := currentNudge(p); n != nil && !n.Escalated {
		h.RetryCount, h.MaxRetries = n.Count, n.Max
		if !n.NextAt.IsZero() {
			h.NextAttemptAt = n.NextAt.UTC()
		}
	}
	return h
}

func visibleInDock(p *assistantwire.RolePipeline, effective assistantwire.RolePipelineEffectiveState) bool {
	if p == nil || !p.ArchivedAt.IsZero() {
		return false
	}
	switch effective {
	case assistantwire.RolePipelineEffectiveStateCompleted,
		assistantwire.RolePipelineEffectiveStateCancelled,
		assistantwire.RolePipelineEffectiveStateClosed,
		assistantwire.RolePipelineEffectiveStateTaskWaiting:
		return false
	}
	return true
}

// suggestedActions lists only the recovery actions the same state accepts, so a recommendation can never be refused
// by the recovery endpoint.
func suggestedActions(p *assistantwire.RolePipeline, facts TaskFacts, effective assistantwire.RolePipelineEffectiveState) []assistantwire.RolePipelineRecoveryAction {
	if p == nil {
		return nil
	}
	switch effective {
	case assistantwire.RolePipelineEffectiveStateCompleted,
		assistantwire.RolePipelineEffectiveStateCancelled,
		assistantwire.RolePipelineEffectiveStateClosed,
		assistantwire.RolePipelineEffectiveStateTaskWaiting:
		return nil
	}
	order := []assistantwire.RolePipelineRecoveryAction{
		assistantwire.RolePipelineRecoveryActionRetryStart,
		assistantwire.RolePipelineRecoveryActionNudgeReceipt,
		assistantwire.RolePipelineRecoveryActionRetryStage,
		assistantwire.RolePipelineRecoveryActionUnblock,
		assistantwire.RolePipelineRecoveryActionSkipReview,
		assistantwire.RolePipelineRecoveryActionHandoffSupervisor,
		assistantwire.RolePipelineRecoveryActionArchive,
	}
	var out []assistantwire.RolePipelineRecoveryAction
	for _, action := range order {
		if suggestedActionAllowed(p, action, facts) {
			out = append(out, action)
		}
	}
	return out
}

// suggestedActionAllowed mirrors the recovery endpoint's eligibility rules for the actions a projection recommends.
func suggestedActionAllowed(p *assistantwire.RolePipeline, action assistantwire.RolePipelineRecoveryAction, facts TaskFacts) bool {
	if p == nil || !action.Valid() || facts.ReadFailed {
		return false
	}
	if action == assistantwire.RolePipelineRecoveryActionArchive {
		return true
	}
	if !p.ArchivedAt.IsZero() || taskFactsClosed(facts) || isTerminalState(p) {
		return false
	}
	if action != assistantwire.RolePipelineRecoveryActionHandoffSupervisor &&
		(facts.Waiting || facts.OwnerHeld || facts.DecisionOpen) {
		return false
	}
	if action == assistantwire.RolePipelineRecoveryActionSkipReview {
		return p.State == assistantwire.RolePipelinePendingReview
	}
	if action == assistantwire.RolePipelineRecoveryActionRetryStart {
		return facts.StartFailed && !facts.StartFailedAt.IsZero() && p.Current == 0 && p.PersonalTurn == nil && p.Delivery == nil &&
			!facts.SessionActive && p.State != assistantwire.RolePipelinePendingReview
	}
	if facts.StartFailed || p.Delivery != nil || p.State == assistantwire.RolePipelinePendingReview {
		return false
	}
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	switch action {
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		if facts.SupervisorSession == "" {
			return false
		}
		return p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework ||
			p.State == assistantwire.RolePipelineNeedsUser || p.State == assistantwire.RolePipelineReady
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock,
		assistantwire.RolePipelineRecoveryActionNudgeReceipt:
	default:
		return false
	}
	if facts.DecisionOpen {
		return false
	}
	if action == assistantwire.RolePipelineRecoveryActionNudgeReceipt {
		if !currentBoundStage(p) && !parallelStageOf(p) {
			return false
		}
		return !pendingAutomaticNudge(p) && manualNudgeAllowed(p, facts)
	}
	if action == assistantwire.RolePipelineRecoveryActionUnblock {
		n := currentNudge(p)
		if p.State != assistantwire.RolePipelineNeedsUser && !(n != nil && n.Escalated) && !handoffClaimed(p) {
			return false
		}
	}
	if (action == assistantwire.RolePipelineRecoveryActionRetryStage || action == assistantwire.RolePipelineRecoveryActionUnblock) &&
		p.Stages[p.Current].PersonalAgent != nil && !p.Stages[p.Current].PersonalAgent.Background {
		return false
	}
	return true
}

func stageName(p *assistantwire.RolePipeline) (string, string) {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return "1", ""
	}
	role := string(p.Stages[p.Current].Role)
	if !ValidRoleSlug(role) {
		role = ""
	}
	return fmt.Sprintf("%d", p.Current+1), role
}

func humanReason(p *assistantwire.RolePipeline, facts TaskFacts, effective assistantwire.RolePipelineEffectiveState) string {
	lang := i18n.Lang(facts.Lang)
	stage, role := stageName(p)
	args := func(extra ...string) i18n.Args {
		a := i18n.Args{"stage": stage, "role": role}
		for i := 0; i+1 < len(extra); i += 2 {
			a[extra[i]] = extra[i+1]
		}
		return a
	}
	if !p.ArchivedAt.IsZero() {
		return i18n.T(lang, "assistant-role_pipeline.reason_archived")
	}
	if effective == assistantwire.RolePipelineEffectiveStateNeedsUser {
		return i18n.T(lang, "assistant-role_pipeline.reason_needs_user")
	}
	if facts.OwnerHeld && effective == assistantwire.RolePipelineEffectiveStateBlocked {
		return i18n.T(lang, "assistant-role_pipeline.reason_owner_held")
	}
	if p.HandedOffToSupervisor && !handedOffActive(p) {
		return i18n.T(lang, "assistant-role_pipeline.reason_handoff_supervisor_pending")
	}
	if handedOffActive(p) {
		return i18n.T(lang, "assistant-role_pipeline.reason_handoff_supervisor")
	}
	switch effective {
	case assistantwire.RolePipelineEffectiveStateReady:
		return i18n.T(lang, "assistant-role_pipeline.reason_ready")
	case assistantwire.RolePipelineEffectiveStateRunning:
		if p.Delivery != nil {
			return i18n.T(lang, "assistant-role_pipeline.reason_handoff_pending")
		}
		return i18n.T(lang, "assistant-role_pipeline.reason_running", args())
	case assistantwire.RolePipelineEffectiveStateRework:
		return i18n.T(lang, "assistant-role_pipeline.reason_rework", args())
	case assistantwire.RolePipelineEffectiveStateReceiptMissing:
		n := currentNudge(p)
		count, maxN := 0, ReceiptNudgeMax
		if n != nil {
			count, maxN = n.Count, n.Max
			if n.Escalated {
				return i18n.T(lang, "assistant-role_pipeline.reason_receipt_missing_escalated", args("max", fmt.Sprintf("%d", maxN)))
			}
		}
		return i18n.T(lang, "assistant-role_pipeline.reason_receipt_missing", args("count", fmt.Sprintf("%d", count), "max", fmt.Sprintf("%d", maxN)))
	case assistantwire.RolePipelineEffectiveStateNeedsUser:
		return i18n.T(lang, "assistant-role_pipeline.reason_needs_user")
	case assistantwire.RolePipelineEffectiveStateBlocked:
		if n := currentNudge(p); n != nil && n.Escalated {
			return i18n.T(lang, "assistant-role_pipeline.reason_receipt_missing_escalated", args("max", fmt.Sprintf("%d", n.Max)))
		}
		if p.HandedOffToSupervisor && p.Supervisor == "" {
			return i18n.T(lang, "assistant-role_pipeline.reason_handoff_supervisor_missing")
		}
		return i18n.T(lang, "assistant-role_pipeline.reason_blocked", args())
	case assistantwire.RolePipelineEffectiveStateFailed:
		return i18n.T(lang, "assistant-role_pipeline.reason_failed")
	case assistantwire.RolePipelineEffectiveStateInterrupted:
		return i18n.T(lang, "assistant-role_pipeline.reason_interrupted", args())
	case assistantwire.RolePipelineEffectiveStateUsageLimit:
		return i18n.T(lang, "assistant-role_pipeline.reason_usage_limit", args())
	case assistantwire.RolePipelineEffectiveStatePendingReview:
		if !FinalPassed(p) {
			return i18n.T(lang, "assistant-role_pipeline.reason_pending_review_unconfirmed")
		}
		return i18n.T(lang, "assistant-role_pipeline.reason_pending_review")
	case assistantwire.RolePipelineEffectiveStateTaskWaiting:
		return i18n.T(lang, "assistant-role_pipeline.reason_task_waiting")
	case assistantwire.RolePipelineEffectiveStateCompleted:
		return i18n.T(lang, "assistant-role_pipeline.reason_completed")
	case assistantwire.RolePipelineEffectiveStateCancelled:
		return i18n.T(lang, "assistant-role_pipeline.reason_cancelled")
	case assistantwire.RolePipelineEffectiveStateClosed:
		return i18n.T(lang, "assistant-role_pipeline.reason_closed")
	default:
		return i18n.T(lang, "assistant-role_pipeline.reason_ready")
	}
}

func technicalDetail(p *assistantwire.RolePipeline, effective assistantwire.RolePipelineEffectiveState, facts TaskFacts) string {
	if p == nil {
		return ""
	}
	parts := []string{
		fmt.Sprintf("state=%s stage=%d/%d effective=%s", p.State, p.Current+1, len(p.Stages), effective),
	}
	if p.ClosedReason != "" {
		parts = append(parts, "closed_reason="+p.ClosedReason)
	}
	if n := p.ReceiptNudge; n != nil {
		parts = append(parts, fmt.Sprintf("receipt_nudge=%d/%d attempts=%d escalated=%t", n.Count, n.Max, n.Attempts, n.Escalated))
	}
	if p.Delivery != nil {
		parts = append(parts, fmt.Sprintf("handoff_pending=%s/%s", p.Delivery.Target.MachineID, p.Delivery.Target.SessionID))
	}
	if n := len(p.Reworks); n > 0 {
		last := p.Reworks[n-1]
		if note := strings.TrimSpace(last.Summary); note != "" {
			parts = append(parts, "last_rework="+textfmt.ClipRunes(textfmt.OneLine(note), 200))
		}
		if len(last.Findings) > 0 {
			parts = append(parts, "last_rework_findings="+textfmt.ClipRunes(textfmt.OneLine(strings.Join(last.Findings, " | ")), 400))
		}
	}
	if n := len(p.Attempts); n > 0 {
		last := p.Attempts[n-1]
		if last.Kind == assistantwire.RoleReceiptBlocked || !last.Accepted {
			detail := strings.TrimSpace(last.Summary)
			if detail == "" {
				detail = last.Reason
			}
			if detail != "" {
				parts = append(parts, "last_receipt="+string(last.Kind)+": "+textfmt.ClipRunes(textfmt.OneLine(detail), 400))
			}
		}
	}
	if detail := strings.TrimSpace(facts.TechnicalDetail); detail != "" {
		parts = append(parts, "task="+textfmt.ClipRunes(textfmt.OneLine(detail), 400))
	}
	return textfmt.ClipRunes(strings.Join(parts, "; "), 600)
}

func currentNudge(p *assistantwire.RolePipeline) *assistantwire.RolePipelineReceiptNudge {
	if p == nil || p.ReceiptNudge == nil {
		return nil
	}
	n := p.ReceiptNudge
	if n.StageIndex != p.Current || n.Round != p.ReworkRounds+1 {
		return nil
	}
	return n
}

func factsBlockAuto(f TaskFacts) bool {
	return f.ReadFailed || f.Done || f.Cancelled || f.TakenOver || f.Superseded || f.Closed || f.StartFailed ||
		f.Waiting || f.DecisionOpen || f.OwnerHeld
}

func stageActiveState(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p != nil && len(p.Reworks) > 0 && p.Reworks[len(p.Reworks)-1].ToStage == p.Current && p.ReworkRounds > 0 {
		return assistantwire.RolePipelineStateRework
	}
	return assistantwire.RolePipelineRunning
}

func activeStateOf(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p.HandoffPriorState == assistantwire.RolePipelineRunning || p.HandoffPriorState == assistantwire.RolePipelineStateRework {
		return p.HandoffPriorState
	}
	return stageActiveState(p)
}

func isTerminalState(p *assistantwire.RolePipeline) bool {
	return p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled
}

func taskFactsClosed(f TaskFacts) bool {
	return f.Done || f.Cancelled || f.TakenOver || f.Superseded || f.Closed
}

func parallelStageOf(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	st := p.Stages[p.Current]
	return len(st.ParallelRoles) > 0 || len(st.VerifySeats) > 0
}

func currentBoundStage(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	ss, ok := StageSessionFor(p, p.Current)
	return ok && ss.SessionID != "" && ss.MachineID != ""
}

func pendingAutomaticNudge(p *assistantwire.RolePipeline) bool {
	n := currentNudge(p)
	return n != nil && !n.Escalated && n.SentAt.IsZero() && n.LastKey != "" &&
		(n.Delivery.AwaitingReceipt() || n.Delivery == "")
}

func manualNudgeStage(p *assistantwire.RolePipeline) bool {
	if !currentBoundStage(p) || p.Delivery != nil || p.HandedOffToSupervisor || !p.ArchivedAt.IsZero() || parallelStageOf(p) {
		return false
	}
	if p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework {
		return true
	}
	n := currentNudge(p)
	ss, _ := StageSessionFor(p, p.Current)
	return p.State == assistantwire.RolePipelineNeedsUser && n != nil && n.Escalated &&
		(n.MachineID == "" || n.MachineID == ss.MachineID) && (n.SessionID == "" || n.SessionID == ss.SessionID)
}

func manualNudgeState(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p.State != assistantwire.RolePipelineNeedsUser {
		return p.State
	}
	if n := currentNudge(p); n != nil && (n.PriorState == assistantwire.RolePipelineRunning || n.PriorState == assistantwire.RolePipelineStateRework) {
		return n.PriorState
	}
	return activeStateOf(p)
}

func manualNudgeAllowed(p *assistantwire.RolePipeline, facts TaskFacts) bool {
	return manualNudgeStage(p) && !pendingAutomaticNudge(p) && !factsBlockAuto(facts) && !facts.SessionActive && facts.ReceiptMissing
}

func (facts *taskFacts) observeReceipt(p *assistantwire.RolePipeline, sessions []proto.Session, now time.Time) {
	facts.ReceiptMissing, facts.receiptUnknown = false, false
	if !manualNudgeStage(p) {
		return
	}
	// An escalation is still a block until the device acknowledges a reminder. Only the observation sees the prior
	// active state.
	active := *p
	active.State = manualNudgeState(p)
	facts.receiptUnknown = len(matchedStageSessions(&active, sessions)) == 0
	facts.ReceiptMissing = ObserveSessions(&active, sessions, now) == assistantwire.RolePipelineEffectiveStateReceiptMissing
}

// SameLifecycleTimes compares task occurrences across a close and a reopen.
func SameLifecycleTimes(done, expectedDone, reopened, expectedReopened *time.Time) bool {
	equal := func(a, b *time.Time) bool {
		return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
	}
	return equal(done, expectedDone) && equal(reopened, expectedReopened)
}
