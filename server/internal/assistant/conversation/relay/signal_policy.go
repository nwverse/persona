package relay

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
)

// SignalClass is g's custody class (#22427; docs/assistant/unified-entry.md "Custody classes"): Return hands the work,
// or what became of it, back, Decision asks for one, and every other signal is a Notice, told on the routine spacing.
func SignalClass(g supervisequeue.Signal) custody.Class {
	if g.P0 {
		return custody.ClassDecision()
	}
	switch g.Kind {
	case truth.Unattended, truth.Escalated, supervisequeue.SigAcceptanceRecheck, supervisequeue.SigReview, supervisequeue.SigIdle, supervisequeue.SigAllStopped, supervisequeue.SigTimedOut, supervisequeue.SigInterrupted, supervisequeue.SigFailed, supervisequeue.SigStarted, supervisequeue.SigOrphaned, supervisequeue.SigRecovered,
		supervisequeue.SigAgentSendReplies, supervisequeue.SigHandoffResult, supervisequeue.SigPRMerged, supervisequeue.SigParentCloseout, supervisequeue.SigPREvent:
		return custody.ClassReturn()
	case supervisequeue.SigNeedsYou, supervisequeue.SigAsk, supervisequeue.SigEscalated, supervisequeue.SigDecide, supervisequeue.SigDecisionReply, supervisequeue.SigParkDecided, supervisequeue.SigOwnerCannot, supervisequeue.SigRecheck,
		supervisequeue.SigUndecidable, supervisequeue.SigDeliveryHold, supervisequeue.SigAdmissionWait, supervisequeue.SigCardlessWait, supervisequeue.SigStuck, supervisequeue.SigStuckEscalated, supervisequeue.SigParkedDue,
		supervisequeue.SigParkContactDue, supervisequeue.SigParkPRReviewDue, supervisequeue.SigTodoReady, supervisequeue.SigNeedsUserExternalInfo, supervisequeue.SigOutageRecovery, supervisequeue.SigOwnerPresent,
		supervisequeue.SigTopicFollowup, supervisequeue.SigPRConflict, supervisequeue.SigEstimateDue, supervisequeue.SigOwnerWords, bgjob.Alert, bgjob.Escalated, bgjob.Completed:
		return custody.ClassDecision()
	}
	switch {
	case g.Kind == supervisequeue.SigUnjudged && !g.JudgeDown, g.Kind == supervisequeue.SigReport && g.Report == supervisequeue.UpReportDone, g.InboxForwardFailed(), g.Kind == supervisequeue.SigCoveredByDone && (g.CoveredByDone == nil || g.CoveredByDone.HealthReason == ""):
		return custody.ClassReturn() // terminal covered-by look-back returns; a health advisory falls through to Notice
	case g.Kind == supervisequeue.SigReport && (g.Report == supervisequeue.UpReportQuestion || g.Report == supervisequeue.UpReportBlocked), g.TodoV2Wake(),
		g.Kind == supervisequeue.SigStalled && g.ReportedBlock(), g.Kind == supervisequeue.SigCheck && g.Report == supervisequeue.CheckDecidedReport:
		return custody.ClassDecision()
	}
	return custody.ClassNotice()
}

// DigestAtOnce also covers a high-priority to-do marked by the enabled digest policy. The verdict is empty on the legacy
// path, where this is exactly SignalClass(g).AtOnce().
func DigestAtOnce(g supervisequeue.Signal) bool {
	return SignalClass(g).AtOnce() || g.DigestUrgency == supervision.UrgencyImmediate
}

// WaitsForRound reports whether g can wait for its conversation's next round when the owner set how often to follow up
// (#52130): a routine check, finished work to review and news of a task's own closeout. What somebody is blocked on,
// what the owner asked for, a failure that needs a remedy and work that DigestUrgency marks (high priority, nearly due, or
// waiting on the owner) cannot, and neither can a kind this does not know.
func WaitsForRound(g supervisequeue.Signal) bool {
	if g.P0 || g.TaskResultID != "" || g.DigestUrgency == supervision.UrgencyImmediate {
		return false
	}
	switch g.Kind {
	case supervisequeue.SigIdle:
		// Those bring an owner's answer, a decision nobody took, or a run that failed or waits for a confirmation.
		return !g.Handoff && !g.SupervisorFollowUp() && !strings.HasPrefix(g.Key, "external-run:")
	case supervisequeue.SigCheck:
		return g.Report != supervisequeue.CheckDecidedReport && g.Report != supervisequeue.CheckErrorReport
	case supervisequeue.SigInbox:
		return !g.InboxForwardFailed() && (g.Inbox == nil || g.Inbox.ToAgent != "unhandled")
	case supervisequeue.SigReview, supervisequeue.SigAcceptanceRecheck, supervisequeue.SigUnjudged, supervisequeue.SigAllStopped, supervisequeue.SigStarted,
		supervisequeue.SigPRMerged, supervisequeue.SigParentCloseout, supervisequeue.SigCoveredByDone, supervisequeue.SigTodoReady,
		supervisequeue.SigBlockersUnblocked:
		return true
	case supervisequeue.SigReport:
		return g.Report != supervisequeue.UpReportQuestion && g.Report != supervisequeue.UpReportBlocked
	case supervisequeue.SigLeaderStuck, supervisequeue.SigForegroundStalled, supervisequeue.SigOverdue, supervisequeue.SigWriteConflict:
		return false // notices, but of something that goes wrong until somebody acts
	}
	return !SignalClass(g).AtOnce()
}

// WaitsOnDecision: somebody waits on what the conversation decides about the signal, so a present owner holds the
// message only for a short time.
func WaitsOnDecision(g supervisequeue.Signal) bool {
	switch g.Kind {
	case supervisequeue.SigReview, supervisequeue.SigStarted, supervisequeue.SigAgentSendReplies:
		return false
	case supervisequeue.SigReport:
		return g.Report == supervisequeue.UpReportQuestion || g.Report == supervisequeue.UpReportBlocked
	}
	return SignalClass(g).AtOnce()
}

// AnyDecision: one of the signals of a supervision message waits on a decision (Message.Urgent).
func AnyDecision(list []supervisequeue.Signal) bool {
	return slices.ContainsFunc(list, func(g supervisequeue.Signal) bool { return WaitsOnDecision(g) })
}
