package taskapp

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Explicit follow-up disposition modes for accepted reviews (#25852).
const (
	FollowUpModeDone      = "done"
	FollowUpModeFixNow    = "fix_now"
	FollowUpModeDecide    = "decide"
	FollowUpModeScheduled = "scheduled"
	FollowUpModeDropped   = "dropped"
)

// NormalizeFollowUpMode trims and lowercases a task_review follow_up_mode argument.
func NormalizeFollowUpMode(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// ValidFollowUpMode reports whether mode is empty (legacy unspecified) or one of the
// explicit follow-up disposition modes.
func ValidFollowUpMode(mode string) bool {
	switch mode {
	case "", FollowUpModeDone, FollowUpModeFixNow, FollowUpModeDecide, FollowUpModeScheduled, FollowUpModeDropped:
		return true
	default:
		return false
	}
}

// FollowUpAllowsNoTodo reports whether mode may dispose of deferred_scope without linking
// a separate follow-up to-do (already resolved in place or explicitly dropped with rationale).
func FollowUpAllowsNoTodo(mode string) bool {
	return mode == FollowUpModeDone || mode == FollowUpModeDropped
}

// NormalizeOptionalFollowUp cleans optional deferred_scope, follow_up_todo_id, and follow_up_mode
// arguments without refusing the review. Non-accepted verdicts and unrecognized modes are cleared
// so invalid states are never stored, and incomplete combinations produce a factual receipt note.
func NormalizeOptionalFollowUp(verdict, deferredScope, followUpID, rawMode string) (scope, id, mode, advisory string) {
	scope = textfmt.Clip(textfmt.OneLine(deferredScope), 600)
	id = strings.TrimSpace(followUpID)
	mode = NormalizeFollowUpMode(rawMode)
	if verdict != "accepted" {
		if scope != "" || id != "" || mode != "" {
			advisory = " Note: deferred_scope, follow_up_todo_id, and follow_up_mode apply to accepted reviews only and were ignored."
		}
		return "", "", "", advisory
	}
	var notes []string
	if mode != "" && !ValidFollowUpMode(mode) {
		notes = append(notes, fmt.Sprintf(" Note: unrecognized follow_up_mode %q was ignored.", mode))
		mode = ""
	}
	if id == "" && !FollowUpAllowsNoTodo(mode) {
		if scope != "" {
			notes = append(notes, " Note: deferred_scope was recorded without a linked follow_up_todo_id.")
		} else if mode == FollowUpModeDecide {
			notes = append(notes, " Note: follow_up_mode decide was not recorded without a follow_up_todo_id.")
		} else if mode != "" {
			notes = append(notes, fmt.Sprintf(" Note: follow_up_mode %q was recorded without a linked follow_up_todo_id.", mode))
		}
	}
	return scope, id, mode, strings.Join(notes, "")
}

// FollowUpLinkAdvisory inspects an optional follow_up_todo_id inside the review write boundary
// and returns a factual receipt note when the referenced to-do is missing, unlinked, or incomplete
// for the recorded follow_up_mode. It never refuses the review.
func FollowUpLinkAdvisory(
	mode, taskID, followUpID string,
	found, linked, isParent, closed, cancelled, failedStart bool,
	hasOpenDecision, hasAnsweredDecision bool,
	hasActiveAgent, hasPlan, hasActiveSupervision bool,
	hasScheduleTime, hasActiveParkWait bool,
) string {
	if followUpID == "" {
		return ""
	}
	if followUpID == taskID {
		return fmt.Sprintf(" Note: follow_up_todo_id %q points to this task itself.", followUpID)
	}
	if !found {
		return fmt.Sprintf(" Note: follow_up_todo_id %q was not found.", followUpID)
	}
	if !linked && !isParent {
		return fmt.Sprintf(" Note: follow_up_todo_id %q is not linked to %s via part_of or after.", followUpID, taskID)
	}
	switch mode {
	case "":
		if closed {
			return fmt.Sprintf(" Note: follow_up_todo_id %q is already closed.", followUpID)
		}
		return ""
	case FollowUpModeDecide:
		if hasOpenDecision || hasAnsweredDecision {
			return ""
		}
		return fmt.Sprintf(" Note: follow_up_todo_id %q has no needs_user decision, so follow_up_mode decide was not recorded.", followUpID)
	case FollowUpModeFixNow:
		if cancelled || failedStart {
			return fmt.Sprintf(" Note: follow_up_todo_id %q is cancelled or failed to start.", followUpID)
		}
		if hasActiveAgent || hasPlan || hasActiveSupervision || closed {
			return ""
		}
		return fmt.Sprintf(" Note: follow_up_todo_id %q has no active Agent, plan, or supervision yet.", followUpID)
	case FollowUpModeScheduled:
		if closed {
			return fmt.Sprintf(" Note: follow_up_todo_id %q is already closed.", followUpID)
		}
		if hasScheduleTime || hasActiveParkWait {
			return ""
		}
		return fmt.Sprintf(" Note: follow_up_todo_id %q has no reminder/due time or active wait yet.", followUpID)
	case FollowUpModeDone:
		if closed && !cancelled && !failedStart {
			return ""
		}
		return fmt.Sprintf(" Note: follow_up_todo_id %q is not completed yet.", followUpID)
	case FollowUpModeDropped:
		if cancelled || (closed && hasAnsweredDecision) {
			return ""
		}
		return fmt.Sprintf(" Note: follow_up_todo_id %q is still open.", followUpID)
	default:
		return ""
	}
}

// FollowUpDecisionPieceAllowed reports whether a supervisor may attach a needs_user owner
// decision directly to an unsupervised linked follow-up child of an ordinary supervised
// parent task without starting an Agent on the child first (#25852).
func FollowUpDecisionPieceAllowed(
	parentFound, parentClosed, parentSupervised, canReviewParent bool,
	childClosed, childHasSupervision, childLinkedToParent bool,
) bool {
	return parentFound && !parentClosed && parentSupervised && canReviewParent &&
		!childClosed && !childHasSupervision && childLinkedToParent
}

// ReviewReply joins a review's note and check evidence into the reply text read by acceptance asks.
func ReviewReply(note string, checks []assistantwire.ReviewCheck) string {
	lines := []string{note}
	for _, c := range checks {
		lines = append(lines, c.Criterion+": "+c.Evidence)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ReworkChecks converts review checks to prompt checks for supervisor rework instructions.
func ReworkChecks(list []assistantwire.ReviewCheck) []prompts.SuperviseCheck {
	out := make([]prompts.SuperviseCheck, 0, len(list))
	for _, c := range list {
		out = append(out, prompts.SuperviseCheck{Criterion: c.Criterion, Met: c.Met, Evidence: c.Evidence})
	}
	return out
}

// ReviewSupersededReason extracts the supervisor's natural-language reason when task_review
// supersedes an earlier pending needs_user decision.
func ReviewSupersededReason(verdict, reason, note, decisionReason string, checks []assistantwire.ReviewCheck) string {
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

// LinkedParentIDs returns the candidate parent IDs (part_of and after) for a linked child to-do.
func LinkedParentIDs(partOf string, after []string) []string {
	out := append([]string(nil), after...)
	if partOf != "" {
		out = append(out, partOf)
	}
	return out
}

// IsActiveSupervisionState reports whether an effective supervision state indicates active
// supervised execution or review rather than waiting on the owner, parked, or terminal.
func IsActiveSupervisionState(state string) bool {
	return state == "" || state == "working" || state == reviewPendingState || state == "rework" || state == UserCheckState
}

// HasScheduleTime reports whether a follow-up to-do carries an explicit reminder, due, or someday time.
func HasScheduleTime(remindAt, dueAt *time.Time, dueDate string, somedayUntil *time.Time) bool {
	return remindAt != nil || dueAt != nil || dueDate != "" || somedayUntil != nil
}

// ReviewStageResult is the verdict that settles one stage of the task's collaboration pipeline, never the task itself.
const ReviewStageResult = "stage"

// ValidateLeaderVerdict checks a task leader's review intent before looking up the worker.
func ValidateLeaderVerdict(verdict, kind, note string, qualityDefect, hasUnmet bool) error {
	switch verdict {
	case "accepted", "rework", "needs_user", "cancelled", ReviewStageResult:
	default:
		return fmt.Errorf("verdict must be accepted, rework, needs_user, cancelled or %s", ReviewStageResult)
	}
	if err := ValidateReworkClassification(verdict, kind, qualityDefect); err != nil {
		return err
	}
	if verdict == "rework" && note == "" && !hasUnmet {
		return fmt.Errorf("rework: say what is missing (a check that is not met, or note)")
	}
	return nil
}

// ValidateVerdict checks review intent before looking up the task.
func ValidateVerdict(verdict, kind, note, reason string, withdraw, userCheck, qualityDefect bool) error {
	switch verdict {
	case "accepted", "rework", "needs_user", "parked", "cancelled":
	case ReviewStageResult:
	default:
		return fmt.Errorf("verdict must be accepted, rework, needs_user, parked, cancelled or %s", ReviewStageResult)
	}
	if err := ValidateReworkClassification(verdict, kind, qualityDefect); err != nil {
		return err
	}

	if withdraw && (verdict != "accepted" || userCheck) {
		return fmt.Errorf("withdraw_needs_user applies to accepted only (without user_check)")
	}
	if withdraw && note == "" && strings.TrimSpace(reason) == "" {
		return fmt.Errorf("withdraw_needs_user: say in note why the user is not needed after all (the decision card is closed with it)")
	}
	return nil
}
