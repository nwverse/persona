package relay

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestWaitsForRound(t *testing.T) {
	kinds := func(waits bool, kinds ...string) map[string]bool {
		m := map[string]bool{}
		for _, k := range kinds {
			m[k] = waits
		}
		return m
	}
	for _, group := range []map[string]bool{
		// Finished work to review, a task's own closeout, and routine checks.
		kinds(true, supervisequeue.SigReview, supervisequeue.SigAcceptanceRecheck, supervisequeue.SigUnjudged, supervisequeue.SigIdle, supervisequeue.SigAllStopped,
			supervisequeue.SigStarted, supervisequeue.SigPRMerged, supervisequeue.SigParentCloseout, supervisequeue.SigCoveredByDone, supervisequeue.SigTodoReady,
			supervisequeue.SigReport, supervisequeue.SigStalled, supervisequeue.SigNoProgress, supervisequeue.SigLoopNoop, supervisequeue.SigParkedSummary, supervisequeue.SigCheck,
			supervisequeue.SigDraftPR, supervisequeue.SigStaleTodo, supervisequeue.SigReviewNudge, supervisequeue.SigInbox, supervisequeue.SigBlockersUnblocked, supervisequeue.SigDirectionIdle),
		// A question, permission or decision somebody is blocked on.
		kinds(false, supervisequeue.SigNeedsYou, supervisequeue.SigAsk, supervisequeue.SigEscalated, supervisequeue.SigDecide, supervisequeue.SigRecheck, supervisequeue.SigUndecidable,
			supervisequeue.SigCardlessWait, supervisequeue.SigDeliveryHold, supervisequeue.SigAdmissionWait, supervisequeue.SigNeedsUserExternalInfo, supervisequeue.SigStuck, supervisequeue.SigStuckEscalated),
		// What the owner said or asked for, and who waits for a reply.
		kinds(false, supervisequeue.SigDecisionReply, supervisequeue.SigOwnerCannot, supervisequeue.SigOwnerPresent, supervisequeue.SigOwnerWords, supervisequeue.SigTopicFollowup,
			supervisequeue.SigParkDecided, supervisequeue.SigParkedDue, supervisequeue.SigParkContactDue, supervisequeue.SigParkPRReviewDue, supervisequeue.SigAgentSendReplies, supervisequeue.SigHandoffResult,
			bgjob.Alert, bgjob.Escalated, bgjob.Completed),
		// A failure that needs a remedy, and a clock that runs out.
		kinds(false, supervisequeue.SigFailed, supervisequeue.SigInterrupted, supervisequeue.SigTimedOut, supervisequeue.SigOrphaned, supervisequeue.SigRecovered, supervisequeue.SigOutageRecovery,
			supervisequeue.SigPREvent, supervisequeue.SigPRConflict, supervisequeue.SigLeaderStuck, supervisequeue.SigForegroundStalled, supervisequeue.SigWriteConflict, supervisequeue.SigOverdue,
			supervisequeue.SigEstimateDue, truth.Unattended, truth.Escalated),
	} {
		for kind, waits := range group {
			if got := WaitsForRound(supervisequeue.Signal{Kind: kind}); got != waits {
				t.Errorf("%s waits for its round: %v, want %v", kind, got, waits)
			}
		}
	}
	for name, g := range map[string]supervisequeue.Signal{
		"a question reported":              {Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion},
		"a block reported":                 {Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportBlocked},
		"a block that stalled":             {Kind: supervisequeue.SigStalled, Report: supervisequeue.UpReportBlocked},
		"a check that failed":              {Kind: supervisequeue.SigCheck, Report: supervisequeue.CheckErrorReport},
		"an external run that failed":      {Kind: supervisequeue.SigIdle, Key: "external-run:ci/1@failed:now"},
		"an Inbox message nobody handled":  {Kind: supervisequeue.SigInbox, Inbox: &prompts.SuperviseInbox{ToAgent: "unhandled"}},
		"a check the owner decided":        {Kind: supervisequeue.SigCheck, Report: supervisequeue.CheckDecidedReport},
		"an answer that was not delivered": {Kind: supervisequeue.SigIdle, Handoff: true},
		"a decision nobody took":           {Kind: supervisequeue.SigIdle, Key: "supervisor-follow-up:1"},
		"a result that was asked for":      {Kind: supervisequeue.SigReview, TaskResultID: "result"},
		"P0 work":                          {Kind: supervisequeue.SigReview, P0: true},
		"high-priority or nearly due work": {Kind: supervisequeue.SigNoProgress, DigestUrgency: supervision.UrgencyImmediate},
		"an Inbox forward that failed":     {Kind: supervisequeue.SigInbox, Report: supervisequeue.InboxForwardFailure, Inbox: &prompts.SuperviseInbox{}},
	} {
		if WaitsForRound(g) {
			t.Errorf("%s waits for the next round", name)
		}
	}
}
