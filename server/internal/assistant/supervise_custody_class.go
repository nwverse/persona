package assistant

import "github.com/nwverse/persona/server/internal/assistant/custody"

// Supervision signals by custody (#22427; the unified dispatch and supervision design, section 3.3; the follow-up
// stalls audit, section 6). Every signal has exactly one class, by what it asks of the conversation it reaches, and the
// class alone decides how soon it goes out:
//
//   - Return: the work, or what became of it, is handed back. Its Agent reported that it is done, it stopped (idle,
//     unjudged, all stopped, timed out, interrupted), its start failed or came back after a retry, nobody works on it
//     any more, or a delivery arrived (the work looks finished, a reply batch settled, a delivery PR merged, a parent's
//     children all closed, a PR event fell back from its Agent, a hand-off result came).
//   - Decision: the conversation has to decide something: an Agent's question, block or card, an owner's answer to act
//     on, a stuck or escalated task, a park, check or look-by time that came, a dependent to-do that is ready, a write
//     conflict, a PR conflict, an estimate that ran out.
//   - Notice: it is only told (progress, no progress, a draft PR, a loop of no-change results, the daily parked
//     summary, a routine check), and it waits behind the routine spacing and the per-recipient cooldown, so that
//     several of them make one wake (#11614).
//
// Return and Decision go out as soon as they are gathered (superviseGather), never behind the routine cooldown or an
// optional batch, and take the held notices for the same conversation with them. An explicit NotBefore (a report held
// for its Agent's stop, a deferred failed-start batch, outage recovery) still applies: it is when the signal exists,
// not how soon it is told.

// custodyClass is g's class. A kind this table does not name is a notice.
func (g superviseSignal) custodyClass() custody.Class {
	switch g.Kind {
	case sigReview, sigIdle, sigAllStopped, sigTimedOut, sigInterrupted, sigFailed, sigStarted, sigOrphaned, sigRecovered,
		sigAgentSendReplies, sigHandoffResult, sigPRMerged, sigParentCloseout, sigPREvent:
		return custody.ClassReturn()
	case sigUnjudged:
		// A stop the judge could not read because it is down is said by every stopped task until the model is back:
		// those are told together, on the routine schedule.
		if g.JudgeDown {
			return custody.ClassNotice()
		}
		return custody.ClassReturn()
	case sigReport:
		switch g.Report {
		case upReportDone:
			return custody.ClassReturn()
		case upReportQuestion, upReportBlocked:
			return custody.ClassDecision()
		}
		return custody.ClassNotice()
	case sigNeedsYou, sigAsk, sigEscalated, sigDecide, sigDecisionReply, sigParkDecided, sigOwnerCannot, sigRecheck,
		sigUndecidable, sigDeliveryHold, sigAdmissionWait, sigCardlessWait, sigStuck, sigStuckEscalated, sigParkedDue,
		sigParkContactDue, sigParkPRReviewDue, sigTodoReady, sigNeedsUserExternalInfo, sigOutageRecovery, sigOwnerPresent,
		sigTopicFollowup, sigPRConflict, sigEstimateDue:
		return custody.ClassDecision()
	case sigStalled:
		if g.reportedBlock() {
			return custody.ClassDecision()
		}
	case sigCheck:
		if g.Report == checkDecidedReport { // the owner answered the decision a check raised
			return custody.ClassDecision()
		}
	case sigInbox:
		if g.inboxForwardFailed() { // the event could not be handed to the task's Agent: it is the conversation's again
			return custody.ClassReturn()
		}
	}
	if g.todoV2Wake() {
		return custody.ClassDecision()
	}
	return custody.ClassNotice()
}

// immediate: g's class goes out as soon as it is gathered, past the shared spacing, the routine cooldown and an
// optional per-recipient batch. A recipient's whole digest goes together when any signal in it is immediate.
func (g superviseSignal) immediate() bool { return g.custodyClass().AtOnce() }
