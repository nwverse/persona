package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// todoTriageFromProjectionView maps a projection TodoSummary into todoTriage so server consumers
// (direction_tree, leader_reports, tasks_snapshot) follow todo/projection.
func todoTriageFromProjectionView(t readmodel.ListedTodo, v assistantwire.TodoSummary, look triageLookup) todoTriage {
	last := triageLastActivity(t, look, time.Time{}, true)
	if last.IsZero() && !v.Since.IsZero() {
		last = v.Since
	}
	at := func(section, rule string) todoTriage {
		return todoTriage{Section: section, Rule: rule, Last: last}
	}
	switch {
	case workspace.ViewIsClosed(v):
		switch v.Reason {
		case assistantwire.TodoReasonCanceled:
			return at(triageCancelled, ruleCancelled)
		case assistantwire.TodoReasonSuperseded:
			return at(triageDone, ruleSuperseded)
		default:
			if v.Section == assistantwire.TodoListSectionJustFinished {
				return at(triageJustDone, ruleClosed)
			}
			return at(triageDone, ruleClosed)
		}
	case v.Section == assistantwire.TodoListSectionNeedsYou:
		switch v.Reason {
		case assistantwire.TodoReasonFailedStart:
			return at(triageWaiting, ruleFailedStart)
		case assistantwire.TodoReasonAgentAsks, assistantwire.TodoReasonInterrupted, assistantwire.TodoReasonStoppedUnfinished:
			return at(triageWaiting, ruleAgentAsks)
		default:
			return at(triageWaiting, ruleOwnerDecides)
		}
	case v.Section == assistantwire.TodoListSectionCanWait:
		// Deferred for the briefing until CanWaitSLAHours expires; not actively stuck or blocking.
		return at(triageWorking, ruleRest)
	case v.Section == assistantwire.TodoListSectionWorking || v.Phase == assistantwire.TodoPhaseWorking:
		return at(triageWorking, ruleAgentRunning)
	case v.Section == assistantwire.TodoListSectionWaiting || v.Phase == assistantwire.TodoPhaseWaiting:
		if v.Reason == assistantwire.TodoReasonPrOpen {
			return at(triagePR, rulePROpen)
		}
		// Parked, active persistent blocker, usage limit, or waiting on someone else:
		// explicitly waiting on a named condition rather than stopped unfinished.
		return at(triageWorking, ruleAgentRunning)
	case v.Section == assistantwire.TodoListSectionJustFinished:
		if v.Line.HasKey(assistantwire.TodoLineKeyAccepted) {
			return at(triageJustDone, ruleAccepted)
		}
		return at(triageJustDone, ruleFinishedUnseen)
	case v.Section == assistantwire.TodoListSectionSomeday || v.Phase == assistantwire.TodoPhaseSomeday:
		return at(triageShelved, ruleStale)
	default:
		if v.Reason == assistantwire.TodoReasonFinishedSeen {
			if v.Line.HasKey(assistantwire.TodoLineKeyAccepted) {
				return at(triageDone, ruleAccepted)
			}
			if !v.Inactive.IsZero() {
				return at(triageShelved, ruleStale)
			}
			// a finished turn the owner has seen, still open: Check and close, never Done (#19378)
			return at(triageCheck, ruleSeen)
		}
		if !v.Inactive.IsZero() {
			return at(triageShelved, ruleStale)
		}
		return at(triageOther, ruleRest)
	}
}
