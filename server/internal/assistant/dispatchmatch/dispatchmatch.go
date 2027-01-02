// Package dispatchmatch holds the deterministic matching and scope rules shared by task_plan,
// agent_start and their Start rechecks: normalized title equality, session-id prefixes, request and
// inbox identity, scope comparison and the read-only overlap approval helpers. It never calls a model,
// reads the store or decides whether two differently scoped tasks are similar: those associations are
// only hints written into the dispatch receipt.
//
// The optional declarations travel as a map from the existing to-do id to its reason; the read-only
// overlap gate is the only reader that still requires one.
//
//persona:layer library
package dispatchmatch

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NormalizeTitle applies the one title comparison form used by exact-title overlap detection.
func NormalizeTitle(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(title)), " "))
}

// SameTitle reports whether two nonempty titles are equal after normalization.
func SameTitle(a, b string) bool {
	na := NormalizeTitle(a)
	return na != "" && na == NormalizeTitle(b)
}

// SessionIDPrefix reports whether token is the first eight hex characters of session.
func SessionIDPrefix(token, session string) bool {
	if len(token) != 8 || !strings.HasPrefix(session, token) {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}

// RequestTokens keeps task and session identifiers intact in an owner's request.
func RequestTokens(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	})
}

// ExplicitToken matches a task ID or the full or abbreviated ID of a non-dismissed session.
func ExplicitToken(tokens []string, id string, agents int, session func(int) (string, bool)) bool {
	for _, token := range tokens {
		if token == id {
			return true
		}
		for i := range agents {
			if sid, dismissed := session(i); !dismissed && sid != "" && (token == sid || SessionIDPrefix(token, sid)) {
				return true
			}
		}
	}
	return false
}

// RequestMatch prefers explicit references over request and Inbox bindings.
// Multiple references need the existing similarity check, just like no match.
func RequestMatch(count int, at func(int) (explicit, sameRequest, sameInbox, sameTitle bool)) (int, assistantwire.PlanOverlapCertainty, bool) {
	type match struct {
		index           int
		confirmed, hard bool
	}
	var exact, bound []match
	for i := range count {
		explicit, sameRequest, sameInbox, sameTitle := at(i)
		m := match{i, sameInbox || sameRequest && sameTitle, sameInbox}
		if explicit {
			exact = append(exact, m)
		} else if sameRequest || sameInbox {
			bound = append(bound, m)
		}
	}
	if len(exact) == 0 {
		exact = bound
	}
	if len(exact) != 1 {
		return -1, assistantwire.PlanOverlapCertaintySuspected, false
	}
	if exact[0].confirmed {
		return exact[0].index, assistantwire.PlanOverlapCertaintyConfirmed, exact[0].hard
	}
	return exact[0].index, assistantwire.PlanOverlapCertaintySuspected, false
}

// ReasonMap preserves the last declaration for each trimmed task ID.
func ReasonMap(count int, at func(int) (string, string)) map[string]string {
	reasons := make(map[string]string, count)
	for i := range count {
		id, reason := at(i)
		reasons[strings.TrimSpace(id)] = strings.TrimSpace(reason)
	}
	return reasons
}

// SortedOverlaps orders a new or cloned slice by the task's position in its plan.
func SortedOverlaps(overlaps []assistantwire.PlanTaskOverlap) []assistantwire.PlanTaskOverlap {
	slices.SortFunc(overlaps, func(a, b assistantwire.PlanTaskOverlap) int {
		return a.TaskIndex - b.TaskIndex
	})
	return overlaps
}

// CoveredBy carries the same task identity for a manual or automatic skip.
func CoveredBy(overlap assistantwire.PlanTaskOverlap, auto bool) *assistantwire.PlanTaskCoveredBy {
	return &assistantwire.PlanTaskCoveredBy{
		TodoID:    overlap.TodoID,
		TodoTitle: overlap.TodoTitle,
		TodoURL:   overlap.TodoURL,
		Auto:      auto,
	}
}

// CoveredRows is the rows, by index, that by finds covered.
func CoveredRows[T any](rows []T, by func(T) *assistantwire.PlanTaskCoveredBy) map[int]*assistantwire.PlanTaskCoveredBy {
	covered := map[int]*assistantwire.PlanTaskCoveredBy{}
	for i, row := range rows {
		if c := by(row); c != nil {
			covered[i] = c
		}
	}
	return covered
}

// Covered reports whether reasons contains a nonempty declaration for todoID.
func Covered(todoID string, reasons map[string]string) bool {
	return strings.TrimSpace(reasons[strings.TrimSpace(todoID)]) != ""
}

// ExistingTodoEntryError points the caller at the to-do that already runs the same work. It is the only
// duplicate refusal left: the same title and directory scope with a live Agent, plus the read-only approval
// gate. Same launch request/Inbox identity without a running Agent, differently scoped titles and shared
// repository links are hints only and never reach here.
func ExistingTodoEntryError(todoID, title, match, target string, canSend, todoDone bool) error {
	if canSend {
		if todoDone {
			return fmt.Errorf("existing closed to-do %s (%q) %s. Its brief is closed and cannot be changed with task_scope. "+
				"Use agent_send to %s if available, or use task_plan with continues and continues_why to replace it on the original to-do. Nothing was dispatched",
				todoID, title, match, target)
		}
		return fmt.Errorf("existing to-do %s (%q) %s. Use agent_send to %s if available, "+
			"or use task_plan with continues and continues_why to replace it on the original to-do. "+
			"For follow-up requirements use task_scope with the full expanded done_when, then agent_send "+
			"(resume=true and resume_why if stopped) to the original session. If this is genuinely separate work, use a title that distinguishes it. Nothing was dispatched",
			todoID, title, match, target)
	}
	return fmt.Errorf("existing to-do %s (%q) %s. "+
		"Use task_plan with continues and continues_why to replace it on the original to-do. If this is genuinely separate work, use a title that distinguishes it. Nothing was dispatched",
		todoID, title, match)
}

// ReadonlyParkedDistinctSatisfied reports whether a non-closed parked read-only to-do is explicitly separated.
// A parked historical investigation may be left open, but only a nonempty, non-internal distinct_from reason can
// clear this execution-time gate. Active or unparked read-only to-dos must continue through the stronger gate.
func ReadonlyParkedDistinctSatisfied(todoID string, todoDone, parked bool, reasons map[string]string, overrideReason string) bool {
	if todoDone || !parked || !Covered(todoID, reasons) {
		return false
	}
	return strings.TrimSpace(reasons[strings.TrimSpace(todoID)]) != strings.TrimSpace(overrideReason)
}

// ReadonlyGateSatisfied reports whether an execution-time read-only scope mismatch against todoID is cleared.
// Non-owner callers (auto-start, agent_start) never pass. An explicit owner Start passes when it carries
// overrideReason, or when the overlapping read-only to-do is already closed (so task_scope/continues cannot widen
// its brief) and the plan explicitly names it in distinct_from (#32128).
func ReadonlyGateSatisfied(todoID string, todoDone bool, reasons map[string]string, ownerStart bool, overrideReason string) bool {
	if !ownerStart {
		return false
	}
	id := strings.TrimSpace(todoID)
	if id == "" {
		return false
	}
	if overrideReason != "" && strings.TrimSpace(reasons[id]) == overrideReason {
		return true
	}
	return todoDone && Covered(id, reasons)
}

// ReadonlyClosedApproved reports whether a closed read-only to-do's overlap gate is satisfied
// for a structured task_plan carrying an explicit distinct_from declaration and a verified
// owner decision recorded after the read-only start (never for direct agent_start or open to-dos).
func ReadonlyClosedApproved(todoID string, todoDone, fromPlan, ownerApproved bool, reasons map[string]string) bool {
	return todoDone && fromPlan && ownerApproved && Covered(todoID, reasons)
}

// ReadonlyClosedAutonomousAllowed requires an explicit separation for a new plan task.
func ReadonlyClosedAutonomousAllowed(todoID string, closed, fromPlan, eligible bool, reasons map[string]string, overrideReason string) bool {
	id := strings.TrimSpace(todoID)
	return closed && fromPlan && eligible && id != "" && Covered(id, reasons) &&
		strings.TrimSpace(reasons[id]) != strings.TrimSpace(overrideReason)
}

// ReadonlyOverlapCleared reports whether any narrow separation or owner-approval exception clears the
// execution-time read-only overlap gate for todoID.
func ReadonlyOverlapCleared(todoID string, todoDone, closedForGood, parked, fromPlan, ownerApproved, ownerStart, ownerView bool,
	reasons map[string]string, overrideReason string, isInternalClosed, autonomousAdmit func() bool) bool {
	if ReadonlyParkedDistinctSatisfied(todoID, todoDone, parked, reasons, overrideReason) ||
		ReadonlyGateSatisfied(todoID, todoDone, reasons, ownerStart || ownerView, overrideReason) ||
		ReadonlyClosedApproved(todoID, closedForGood, fromPlan, ownerApproved, reasons) {
		return true
	}
	if ownerView {
		return ReadonlyClosedAutonomousAllowed(todoID, closedForGood, fromPlan, isInternalClosed(), reasons, overrideReason)
	}
	return autonomousAdmit != nil && autonomousAdmit()
}

// AdmitReadonlyReviews verifies every closed read-only review named in reasons so a single winning match
// cannot hide another unapproved closed read-only review.
func AdmitReadonlyReviews(matchedID string, reasons map[string]string, overrideReason string,
	lookup func(id string) (ok, closedForGood, readonly, ownerApproved, internalClosed bool),
	admitMatch func(id string) bool) bool {
	for id := range reasons {
		ok, closedForGood, readonly, ownerApproved, internalClosed := lookup(id)
		if !ok {
			return false
		}
		if id != matchedID && (!closedForGood || !readonly || ownerApproved) {
			continue
		}
		if !ReadonlyClosedAutonomousAllowed(id, closedForGood, true, internalClosed, reasons, overrideReason) || !admitMatch(id) {
			return false
		}
	}
	return true
}

// ReusableSession reports whether a linked Agent session can still be reused for dispatch matching.
func ReusableSession(reachable, archived, deleted, full, compactable, mayResume, idleOrDone, workingOrNeedsYou, stoppedWithCaps bool) bool {
	if !reachable || archived || deleted || full && !compactable || !mayResume {
		return false
	}
	return idleOrDone && !workingOrNeedsYou || stoppedWithCaps
}

// OverlapCertainty maps a confirmed-scope flag to the wire overlap certainty.
func OverlapCertainty(confirmed bool) assistantwire.PlanOverlapCertainty {
	if confirmed {
		return assistantwire.PlanOverlapCertaintyConfirmed
	}
	return assistantwire.PlanOverlapCertaintySuspected
}

// ReadonlyOverlapErrorKey returns the i18n catalog key for a read-only scope mismatch refusal.
// A closed read-only to-do cannot be modified with task_scope, so callers are directed to a Start-gated separate plan.
func ReadonlyOverlapErrorKey(todoDone bool) string {
	if todoDone {
		return "assistant-tasks.readonly_overlap_closed"
	}
	return "assistant-tasks.readonly_overlap"
}

// ReadonlyScopeOwnerErrorKey returns the i18n catalog key when an unapproved writable
// continuation targets a read-only to-do. A closed to-do cannot accept needs_user or
// task_scope, so callers are directed to plan a separate writable task instead.
func ReadonlyScopeOwnerErrorKey(todoDone bool) string {
	if todoDone {
		return "assistant-tasks.readonly_overlap_closed"
	}
	return "assistant-tasks.readonly_scope_owner"
}

// ReadonlyScopeWaitHintKey returns the i18n catalog key for the waiting-card hint on a
// read-only-to-writable scope gate, avoiding illegal needs_user guidance when the target is closed.
func ReadonlyScopeWaitHintKey(todoDone bool) string {
	if todoDone {
		return "assistant-tasks.readonly_scope_wait_hint_closed"
	}
	return "assistant-tasks.readonly_scope_wait_hint"
}

// ContinuationContractError returns a state-accurate refusal when a continuation or to-do reuse
// tries to change work_mode or completion_mode. Closed to-dos cannot accept task_scope.
func ContinuationContractError(taskNum int, todoID string, continuation, todoDone bool) error {
	if todoDone {
		return fmt.Errorf("task %d: to-do %s is already closed so its brief and task contract cannot be changed with task_scope; plan a separate task naming %s in distinct_from instead", taskNum, todoID, todoID)
	}
	if continuation {
		return fmt.Errorf("task %d: a continuation keeps its task contract. Use task_scope to change work_mode or completion_mode first", taskNum)
	}
	return fmt.Errorf("task %d: this to-do already has a task contract. Use task_scope to change work_mode or completion_mode", taskNum)
}
