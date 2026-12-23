package rolepipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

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
	if sum.LastFinding == "" && (effective == assistantwire.RolePipelineEffectiveStateBlocked || effective == assistantwire.RolePipelineEffectiveStateFailed || effective == assistantwire.RolePipelineEffectiveStateInterrupted || effective == assistantwire.RolePipelineEffectiveStateNeedsUser) {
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

// SupervisorHandoffSignal builds the idempotent supervision signal key and agent-facing detail for a handoff. The
// key depends only on the task and the stable recovery operation key, never on the mutable document revision, so a
// retried handoff (including after a restart) addresses the same supervision signal.
func SupervisorHandoffSignal(todoID, key, note string) (string, string) {
	detail := "Collaboration pipeline handoff: continue this pipeline in place. The owner handed it to you."
	if note != "" {
		detail += " Note: " + note
	}
	return fmt.Sprintf("role-pipeline-handoff:%s:%s", todoID, key), detail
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
		if recoveryActionAllowed(p, action, facts, "") == nil {
			out = append(out, action)
		}
	}
	return out
}

func stageName(p *assistantwire.RolePipeline) (string, string) {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return "1", ""
	}
	stage := p.Stages[p.Current]
	return fmt.Sprintf("%d", p.Current+1), string(stage.Role)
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

// publicFinding keeps a short human-readable finding for compact rows and strips raw paths, commands and stack-like
// diagnostics, which belong only to technical_detail.
func publicFinding(raw string) string {
	s := strings.TrimSpace(textfmt.OneLine(raw))
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.ContainsAny(s, "/\\`\"'|&;<>$(){}[]=") || strings.Contains(s, "--") || strings.HasPrefix(s, "-") {
		return ""
	}
	if strings.Contains(lower, "exec:") || strings.Contains(lower, "spawn") || strings.Contains(lower, "no such file") ||
		strings.Contains(lower, "$path") || strings.Contains(lower, "bin/") || strings.Contains(lower, "command not found") ||
		strings.Contains(lower, "permission denied") || strings.Contains(lower, "exit status") {
		return ""
	}
	for _, field := range strings.Fields(lower) {
		token := strings.Trim(field, ".,:;!?")
		if strings.HasPrefix(token, "-") || launchCommandToken(token) {
			return ""
		}
	}
	return textfmt.ClipRunes(s, 200)
}

// launchCommandToken matches common launcher/CLI executable names that must never reach a compact row even when the
// failure text carries no path or flag.
func launchCommandToken(token string) bool {
	switch token {
	case "claude", "codex", "opencode", "herdr", "paseo", "node", "npm", "npx", "pnpm", "yarn", "bun",
		"python", "python3", "bash", "zsh", "lldb", "xcrun", "gradle", "cargo", "rustc", "launchctl":
		return true
	}
	return strings.HasSuffix(token, ".exe") || strings.HasSuffix(token, "()") || strings.HasPrefix(token, "./")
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

// NeedsReceiptWatch reports whether p is an active single stage with a bound session whose normal stop without a
// receipt must be watched by the periodic self-heal sweep.
func NeedsReceiptWatch(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Delivery != nil || p.HandedOffToSupervisor || !p.ArchivedAt.IsZero() {
		return false
	}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
		return false
	}
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	if len(p.Stages[p.Current].ParallelRoles) > 0 || len(p.Stages[p.Current].VerifySeats) > 0 {
		return false
	}
	ss, ok := StageSessionFor(p, p.Current)
	return ok && ss.SessionID != ""
}

// nextReceiptNudgeAt is the next moment the missing-receipt timer should fire when a persisted reminder needs a
// retry or its escalation deadline is due. A brand-new stage without a nudge relies on the periodic sweep instead.
func nextReceiptNudgeAt(p *assistantwire.RolePipeline, now time.Time) (time.Time, bool) {
	if p == nil || !NeedsReceiptWatch(p) {
		return time.Time{}, false
	}
	n := currentNudge(p)
	if n == nil || n.Escalated {
		return time.Time{}, false
	}
	if n.Count == 0 {
		return time.Time{}, false
	}
	if n.NextAt.IsZero() {
		return now, true
	}
	if !n.NextAt.After(now) {
		return now, true
	}
	return n.NextAt, true
}
