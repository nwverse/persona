package supervisequeue

import "fmt"

// HasPendingTurnSignal reports whether pending already carries SigReview or another turn-ending signal for todoID,
// so a pre-lock activeReviews snapshot never re-holds SigReport(done) after auto-review has finished.
func HasPendingTurnSignal(pending map[string]Signal, todoID string) bool {
	if _, ok := pending[todoID+"|"+SigReview]; ok {
		return true
	}
	for _, other := range pending {
		if other.Todo == todoID && other.TurnSignalKind() {
			return true
		}
	}
	return false
}

// NeedsRevalidation reports whether an untried signal must stay in pending for delivery-time
// revalidation rather than being persisted into a rendered queued relay.
func NeedsRevalidation(g Signal) bool {
	return g.DeadlineWake() || g.MatterWake() || g.Kind == SigAdmissionWait || g.Kind == SigParkContactDue || g.Kind == SigParkPRReviewDue || g.Kind == SigPRConflict || g.Kind == SigDraftPR || g.Kind == SigPREvent || g.Kind == SigDecisionReply || g.Kind == SigTopicFollowup ||
		g.Kind == SigAgentSendReplies ||
		g.Kind == SigNeedsUserExternalInfo && g.PREventID != "" ||
		g.Kind == SigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled"
}

// EventActionable reports whether g asks its receiver for something, so that a message with it is never cut.
func EventActionable(g Signal) bool {
	switch g.Kind {
	case SigNeedsYou, SigAsk, SigEscalated, SigDecide, SigRecheck, SigUndecidable, SigOwnerCannot, SigCardlessWait,
		SigDecisionReply, SigOwnerPresent, SigDeliveryHold, SigParkDecided, SigOwnerWords:
		return true
	case SigCheck:
		return g.Report == CheckDecidedReport
	case SigReport:
		return g.Report == UpReportQuestion || g.Report == UpReportBlocked
	}
	return false
}

// DriftCheckEligible reports whether g tells of a point of the work where a drift check makes sense.
func DriftCheckEligible(g Signal) bool {
	switch g.Kind {
	case SigReview, SigIdle, SigUnjudged, SigStalled, SigNoProgress, SigLoopNoop,
		SigAllStopped, SigInterrupted, SigTimedOut, SigOverdue, SigEstimateDue, SigStuck:
		return true
	case SigReport:
		return g.Report == UpReportBlocked || g.Report == UpReportDone || g.Report == UpReportQuestion
	default:
		return false
	}
}

// QueuedKey is what a queued copy of g covers: of a job, only the exact incident or reminder.
func QueuedKey(g Signal) [3]string {
	if g.Kind == SigAllStopped {
		return [3]string{g.Recipient, g.ID(), g.Key}
	}
	key := g.Key
	if j := g.BgJob; j != nil {
		key = fmt.Sprintf("%s#%d#%d", key, j.IncidentSeq, j.Reminder)
	}
	return [3]string{g.To, g.ID(), key}
}
