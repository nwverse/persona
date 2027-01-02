package book

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ParkSessions is one machine's tab-session read used by park target verification.
type ParkSessions struct {
	list []proto.Session
	err  error
}

func NewParkSessions(list []proto.Session, err error) ParkSessions {
	return ParkSessions{list: list, err: err}
}
func (s ParkSessions) List() []proto.Session { return s.list }
func (s ParkSessions) Err() error            { return s.err }

// ParkTarget is the immutable external evidence target sampled before a review.
type ParkTarget struct {
	segments []string
	queryID  string
	lists    map[string]ParkSessions
}

func NewParkTarget(segments []string, queryID string) ParkTarget {
	return ParkTarget{segments: segments, queryID: queryID}
}
func (t ParkTarget) Segments() []string             { return t.segments }
func (t ParkTarget) QueryID() string                { return t.queryID }
func (t ParkTarget) Lists() map[string]ParkSessions { return t.lists }
func (t *ParkTarget) SetList(machine string, sessions ParkSessions) {
	if t.lists == nil {
		t.lists = map[string]ParkSessions{}
	}
	t.lists[machine] = sessions
}

func (b *Book) checkReviewGuard(ctx context.Context, tx *ledgerTx, in ReviewInput, out *ReviewOutcome) bool {
	if in.tool {
		return b.checkToolReviewGuard(ctx, tx, in, out)
	}
	return b.checkLeaderReviewGuard(ctx, tx, in, out)
}

func (b *Book) checkToolReviewGuard(ctx context.Context, tx *ledgerTx, in ReviewInput, out *ReviewOutcome) bool {
	h := in.host
	cur := tx.t
	f := in.facts
	out.curOpen = cur.DoneAt == nil || cur.FollowUpStartFailed()
	if f.verdict == ReviewAccepted && f.ownerClaimID != "" && cur.Supervision != nil && cur.Supervision.AutoReview != nil {
		out.ownerDecisionID = h.VerifiedOwnerAutoReviewDecision(ctx, cur, f.ownerClaimID, cur.Supervision.AutoReview.StartedAt)
	}
	out.carryFindings = f.restartUserCheck && out.curOpen && cur.Supervision != nil &&
		cur.Supervision.StateOf(cur) == ReviewUserCheck && cur.Supervision.Investigation != nil &&
		cur.Supervision.Investigation.Current(cur, cur.Supervision)
	if f.structuredDrop {
		if err := h.ValidateFindingDropOptions(cur, f.decision.options, time.Time{}); err != nil {
			out.findingErr = err
			return false
		}
	}
	if f.terminating && !terminationRoundCurrent(cur, f.terminationAt) {
		out.criteriaErr = acceptance.ErrRoundOver
		return false
	}
	if !criteriaCurrent(f, cur) {
		out.criteriaErr = h.CriteriaChangedError()
		return false
	}
	if f.followUpID != "" {
		followUp, err := h.ValidateFollowUpDisposition(ctx, cur, f.followUpID, f.followUpMode)
		if err != nil {
			out.followUpErr = err
			return false
		}
		criteria := []string(nil)
		if followUp.Supervision != nil {
			criteria = followUp.Supervision.DoneWhen
		}
		out.gapDisposition = out.gapDisposition.WithFollowUp(followUp.Title, followUp.Notes, criteria...)
	}
	if f.coverTargetID != "" {
		target, err := h.ValidateCoveredByTarget(cur.ID, f.coverTargetID)
		if err != nil {
			out.coverTargetErr = err
			return false
		}
		if f.coverFingerprint != "" && coveredByScopeFingerprint(target) != f.coverFingerprint {
			out.coverTargetErr = db.ErrTodoCoveredByChanged
			return false
		}
		out.gapDisposition = coveredByGapDisposition(out.gapDisposition, target)
	}
	if f.verdict != ReviewParked && f.verdict != ReviewAccepted && f.verdict != ReviewCancelled {
		return true
	}
	if !h.CanReviewLedger(ctx, cur, f.self, cur.Supervision) {
		out.unauthorized = true
		return false
	}
	if f.verdict == ReviewParked {
		park := f.park
		if !f.parkChecked.IsZero() && (ctx.Err() != nil || !slices.EqualFunc(cur.Agents, f.before.Agents, SameOwnerResultAgent) ||
			!h.TaskWorkCurrent(cur.ID, f.parkChecked) || h.TaskStartOnWay(cur.ID) ||
			!f.parkConnections.Current(h.MachineFresh, h.ProofEpoch)) {
			out.parkTargetErr = errors.New("task changed before parking was recorded; review it again")
			return false
		}
		if err := h.VerifyParkTarget(cur, f.parkTarget); err != nil {
			out.parkTargetErr = err
			return false
		}
		if park.OwnerDate {
			if _, err := h.ParkDecision(ctx, cur.ID, park.WaitingOn, park.Evidence.Target, time.Now(), park.Until); err != nil {
				out.parkTargetErr = err
				return false
			}
		}
	}
	if f.park.Evidence != nil {
		f.park.Evidence.SupervisorInitiated = f.verdict == ReviewParked
	}
	if cur.DoneAt != nil && !cur.FollowUpStartFailed() {
		return true
	}
	if f.verdict == ReviewAccepted && !f.userCheck &&
		(cur.InboxItem != f.before.InboxItem || cur.PlanID != f.before.PlanID || cur.Audience != f.before.Audience ||
			!h.OwnerDeliveryCurrent(cur, in.close.ownerDelivery)) {
		out.ownerResultChanged = true
		return false
	}
	if f.verdict == ReviewAccepted {
		if f.outcome != acceptance.OutcomeCannot {
			out.findingErr = h.RequireMatterReport(ctx, cur)
		}
		if out.findingErr == nil {
			out.findingErr = h.DeliveryHoldAcceptError(cur, f.outcome, f.userCheck, f.withdraw, false, f.note, f.reason)
		}
		if out.findingErr == nil && !f.userCheck {
			out.findingErr = h.AcceptMatterStep(ctx, cur, out.gapDisposition, f.coverTargetID != "", false)
		}
		if out.findingErr != nil {
			return false
		}
	}
	if !(f.verdict == ReviewCancelled && h.InvestigationCancelAllowed(cur, f.cancelChecked, f.cancelGone, false)) {
		out.findingErr = h.InvestigationTransitionError(ctx, cur, cur.Supervision, f.park.Evidence, f.staleChecked, f.staleGone)
	}
	if out.findingErr == nil && f.verdict != ReviewParked {
		var acceptedChecks []ReviewCheck
		if f.verdict == ReviewAccepted && f.outcome != acceptance.OutcomeCannot {
			acceptedChecks = f.checks
		}
		if f.verdict == ReviewCancelled {
			out.findingErr = h.ReceivedFindingsCancelError(ctx, cur)
		} else {
			out.findingErr = h.ReceivedFindingsCloseError(cur, acceptedChecks)
		}
	}
	return out.findingErr == nil
}

func (b *Book) checkLeaderReviewGuard(ctx context.Context, tx *ledgerTx, in ReviewInput, out *ReviewOutcome) bool {
	h := in.host
	cur := tx.t
	f := in.facts
	out.curOpen = cur.DoneAt == nil || cur.FollowUpStartFailed()
	if out.curOpen && f.verdict == ReviewAccepted {
		out.findingErr = h.RequireMatterReport(ctx, cur)
		if out.findingErr == nil {
			out.findingErr = h.DeliveryHoldAcceptError(cur, "", false, false, true, f.note, f.reason)
		}
		if out.findingErr == nil {
			out.findingErr = h.AcceptMatterStep(ctx, cur, acceptgap.Disposition{}, false, true)
		}
		if out.findingErr != nil {
			return false
		}
	}
	if !(f.verdict == ReviewCancelled && h.InvestigationCancelAllowed(cur, f.cancelChecked, f.cancelGone, true)) {
		out.findingErr = h.InvestigationTransitionError(ctx, cur, cur.Supervision, nil, f.staleChecked, f.staleGone)
	}
	if out.findingErr == nil {
		var acceptedChecks []ReviewCheck
		if f.verdict == ReviewAccepted {
			acceptedChecks = f.checks
		}
		out.findingErr = h.ReceivedFindingsCloseError(cur, acceptedChecks)
	}
	return out.findingErr == nil
}

func coveredByGapDisposition(d acceptgap.Disposition, t Todo) acceptgap.Disposition {
	var criteria []string
	if t.Supervision != nil {
		criteria = t.Supervision.DoneWhen
	}
	return d.WithCoveredBy(t.ID, t.Title, t.Notes, criteria...)
}

func SameOwnerResultAgent(a, b TodoAgent) bool {
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.LinkedAt.Equal(b.LinkedAt) &&
		sameOptionalTime(a.ReleasedAt, b.ReleasedAt) && sameOptionalTime(a.DismissedAt, b.DismissedAt)
}

func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func (b *Book) acceptDisposition(in ReviewInput, ownerDecisionID string) codereview.AcceptDisposition {
	f := in.facts
	d := codereview.NewAcceptDisposition(f.outcome, f.followUpID, f.deferredScope, f.coverTargetID, ownerDecisionID,
		codereview.WaiverReason(f.autoReviewWaiver), f.userCheck).
		WithReviewTarget(f.autoReviewID, f.autoReviewRound, f.autoTaskRound)
	if f.followUpID != "" {
		if followUp, ok := b.Now(f.followUpID); ok {
			var criteria []string
			if followUp.Supervision != nil {
				criteria = followUp.Supervision.DoneWhen
			}
			d = d.WithFollowUp(followUp.Title, followUp.Notes, criteria...)
		}
	}
	if f.coverTargetID != "" {
		if target, ok := b.Now(f.coverTargetID); ok {
			var criteria []string
			if target.Supervision != nil {
				criteria = target.Supervision.DoneWhen
			}
			d = d.WithCoveredBy(target.Title, target.Notes, criteria...)
		}
	}
	return d
}

func criteriaCurrent(f ReviewFacts, t Todo) bool {
	return !f.selectorsResolved || t.Supervision != nil && slices.Equal(f.doneWhen, t.Supervision.DoneWhen)
}

func terminationRoundCurrent(t Todo, askedAt time.Time) bool {
	if t.Supervision == nil {
		return false
	}
	for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
		r := t.Supervision.Reviews[i]
		if r.Verdict == ReviewNeedsUser && !r.At.IsZero() && r.At.Equal(askedAt) {
			return true
		}
	}
	return false
}

func (b *Book) applyReviewMutation(ctx context.Context, tx *ledgerTx, in ReviewInput, close *ReviewClose, out *ReviewOutcome) bool {
	if in.tool {
		return b.applyToolReview(ctx, tx, in, close, out)
	}
	return b.applyLeaderReview(ctx, tx, in, close, out)
}

func (b *Book) applyToolReview(ctx context.Context, tx *ledgerTx, in ReviewInput, close *ReviewClose, out *ReviewOutcome) bool {
	h := in.host
	t := in.facts.before
	v := tx.v
	f := in.facts
	verdict := f.verdict
	park := f.park
	if park.Evidence != nil {
		park.Evidence = park.Evidence.Clone()
	}
	if f.rechecking {
		pending := PendingDeliveryRecheck(v)
		if pending == nil || pending.Key != f.deliveryReviewKey ||
			h.DeliveryRecheckKey(OwnerDeliveryReview(v).At, f.delivery) != pending.Key {
			out.findingErr = db.ErrTodoDeliveryChanged
			return false
		}
	}
	if !h.CanReviewLedger(ctx, t, f.self, v) {
		out.unauthorized = true
		return false
	}
	if f.withdraw && v.State != ReviewNeedsUser && v.Waits == nil {
		out.withdrawGone = true
		return false
	}
	if verdict == ReviewAccepted && v.AutoReview != nil {
		inView := v.AutoReview.ViewInput(t.ID, time.Now().UTC())
		disposition := b.acceptDisposition(in, out.ownerDecisionID)
		if err := codereview.AcceptQualityRefusal(inView, v.AutoReview.Round, v.Round, disposition, f.reviewFallback); err != nil {
			out.autoReviewErr = err
			return false
		}
		out.autoDisposition = codereview.AcceptDispositionRecord(inView, v.AutoReview.Round, v.Round, disposition)
		if close != nil {
			close.expected.CheckTx = taskapp.AutoReviewAcceptTxCheck(out.ownerDecisionID, t.ID, t.CreatedAt, t.ReopenedAt,
				f.autoStartedAt, string(f.autoReviewID), f.autoReviewRound, f.autoTaskRound)
		}
	}
	if verdict == ReviewCancelled && close != nil {
		close.expected = h.ChainCancelHandoffGuard(close.expected, t)
	}
	if verdict == ReviewAccepted {
		if err := h.AcceptWriteRefusal(ctx, t, out.curOpen, v.ResumedAt, f.stopCheck); err != nil {
			out.resumedErr = err
			return false
		}
	}
	if verdict == ReviewAccepted && (t.DoneAt == nil || t.FollowUpStartFailed()) && v.Waits != nil && !f.withdraw {
		w := *v.Waits
		out.waiting = &w
		return false
	}
	if verdict == ReviewAccepted && f.outcome != acceptance.OutcomeCannot {
		out.gapDisposition = out.gapDisposition.WithDoneWhen(v.DoneWhen)
		if err := f.acceptedGaps.Recheck(f.givenChecks, f.note, f.reason, out.gapDisposition, acceptlanding.DeclinesGap); err != nil {
			out.criteriaErr = err
			return false
		}
		if f.modelLed {
			out.criteriaErr = taskapp.ModelLedReviewCriteriaError(v.DoneWhen, f.note, f.givenChecks)
		} else if !f.userCheck {
			out.criteriaErr = h.CompleteGapCriteriaError(v.DoneWhen, f.givenChecks, f.note, f.reason, out.gapDisposition)
		} else {
			out.criteriaErr = taskapp.CompleteReviewCriteriaError(v.DoneWhen, f.givenChecks)
		}
		if out.criteriaErr != nil {
			return false
		}
	}
	out.judgedDone = v.State == ReviewPending
	out.wasNeedsUser = v.StateOf(t) == ReviewNeedsUser
	if f.isMain && (v.Supervisor == "" || h.FormerMainSupervisor(ctx, v.Supervisor) ||
		!v.Assigned() && !h.SupervisorIsLeader(ctx, v.Supervisor) && !h.IsLeaderRef(v.Supervisor)) {
		v.Supervisor = f.self
	} else if v.Supervisor == "" {
		v.Supervisor = t.Origin
	}
	if verdict == ReviewRework {
		if blocked, safetyCap, count := v.ReworkBlockedWithLimit(f.reworkKind, f.modelLed, f.reworkCap); blocked {
			if !f.decided || f.decision.key == "" {
				out.refused, out.refusedSafetyCap, out.refusedCount = true, safetyCap, count
				return false
			}
			verdict = ReviewNeedsUser
			out.verdict = verdict
			out.over, out.overSafetyCap, out.overCount = true, safetyCap, count
		}
	}
	if verdict == ReviewParked {
		renewWatch := LatestParkReading(v).WatchCanRenew(h.WatchStallSettings(ctx), time.Now(), park.Evidence)
		if f.coverTargetID != "" {
			park.Count = 1
			if prev := v.Parking(); prev != nil {
				park.Count = prev.Parks + 1
			}
		} else if prev := v.Parking(); prev != nil && prev.WaitReading == nil && !renewWatch && !ReminderOnlyPark(park.Evidence) {
			if prev.Parks > parkwatch.ReparkLimit(f.modelLed) {
				out.parks = prev.Parks
				return false
			}
			park.Count = max(1, prev.Parks) + 1
		} else {
			waitReading, err := v.NextParkReading(park, f.checks, renewWatch)
			if err != nil {
				out.waitProgressErr = err
				return false
			}
			out.waitReading = waitReading
			park.Count, park.WaitReading = waitReading.Count, waitReading
		}
	}
	r := TaskReview{
		Link: textfmt.ValidWebURL(f.link), Links: f.links,
		By: h.ScheduledReviewBy(ctx),
		At: time.Now().UTC(), Verdict: verdict, Checks: f.checks, Note: f.note, Reason: f.reason,
		UserCheck: f.userCheck, DeferredScope: f.deferredScope, FollowUpTodoID: f.followUpID,
		FollowUpMode: f.followUpMode, WithdrewNeedsUser: f.withdraw, Cannot: f.outcome == acceptance.OutcomeCannot,
		VerifiedDelivery: f.delivery, DeliveryVerification: f.reviewEvidence, AutoReviewDisposition: out.autoDisposition,
		EvidenceDetail: strings.TrimSpace(f.acceptedGaps.SkippedNote()),
	}
	if verdict == ReviewAccepted && (t.DoneAt == nil || t.FollowUpStartFailed()) {
		r.UnconfirmedOwnerInstructions = v.UnconfirmedOwnerInstructions(t.Agents)
	}
	out.reviewedAt = r.At
	out.verdict = r.Verdict
	if f.userCheck {
		r.Reason, r.Link = strings.TrimSpace(f.reason), textfmt.ValidWebURL(f.link)
	}
	if out.carryFindings && (verdict == ReviewNeedsUser || verdict == ReviewParked) {
		v.Investigation.RestartAt = out.reviewedAt
	}
	v.ApplyChecks(f.checks, r.At, "supervisor:"+f.self)
	if verdict == ReviewNeedsUser {
		r.DecisionKey = f.decision.key
		r.Depth = f.decision.depth
		r.WhyOwner, r.Headline, r.Reason, r.EvidenceDetail, r.Recommend =
			f.decision.whyOwner, f.decision.headline, f.decision.reason, f.decision.evidenceDetail, f.decision.recommend
		if f.decision.visualEvidence != nil {
			r.VisualEvidence = f.decision.visualEvidence.Clone()
		}
		r.Options, r.CostOfWaiting, r.CanWait = f.decision.options, f.decision.costOfWaiting, f.decision.canWait
		if f.parkDelayConsent {
			r.ParkDelay = &ParkDelayState{Reason: park.Reason, Until: park.Until, WaitingOn: park.WaitingOn, Evidence: park.Evidence.Clone(), Supervisor: f.self}
		}
		if !f.findingDrop && !f.deadline.IsZero() {
			at := f.deadline.UTC()
			r.Deadline = &at
		}
		if !f.findingDrop && f.reversible != nil {
			rev := *f.reversible
			r.Reversible = &rev
		}
	}
	if verdict == ReviewRework {
		round, stalled := v.ApplyReworkAccounting(f.reworkKind)
		r.Round, r.ReworkKind, r.StalledReworkRounds, r.QualityDefect = round, f.reworkKind, stalled, f.qualityDefect
		if !f.pipelineRerouted && !f.pipelineReadOnlyBlock {
			r.Delivery = assistantwire.ManualRework{Attempt: newProjectHex(12), State: assistantwire.ReworkNotSent}
		}
	}
	if f.pipelineWrite != nil && verdict != f.pipelinePlannedVerdict {
		pw := *f.pipelineWrite
		pw.Pipeline = nil
		out.pipelineWrite = &pw
		out.pipelineSkipped = true
		// The write goes along with the ledger: without its document it only checks that nobody moved the pipeline.
		if tx.sg.Pipeline != nil {
			tx.sg.Pipeline = &pw
		}
		if close != nil && close.expected.Pipeline != nil {
			close.expected.Pipeline = &pw
		}
	}
	if verdict == ReviewParked {
		r.Reason, r.Until, r.WaitingOn, r.Parks = park.Reason, park.Until, park.WaitingOn, park.Count
		r.WaitReading = out.waitReading
		if park.Evidence != nil {
			r.Evidence = park.Evidence.Clone()
			r.Evidence.RecordedBy = f.self
			if park.Evidence.WakeOn != nil {
				r.Evidence.WakeOn.After(v.LastParkWakeOn())
			}
		} else if f.coverTargetID != "" {
			r.Evidence = &ParkEvidence{Kind: "covered_by", Target: f.coverTargetID, RecordedBy: f.self}
		}
	}
	if out.wasNeedsUser {
		out.supersededReason = taskapp.ReviewSupersededReason(verdict, f.reason, f.note, f.decision.reason, f.checks)
		r.SupersededReason = out.supersededReason
	}
	v.State, v.Waits = verdict, nil
	if verdict == ReviewAccepted || verdict == ReviewCancelled {
		v.ResumedAt = nil
	}
	v.FollowedUpAt = &r.At
	if verdict == ReviewAccepted && f.userCheck {
		v.State = ReviewUserCheck
	}
	if f.hasPriorReply && verdict == ReviewNeedsUser {
		v.State = ReviewPending
	}
	v.DecideReview(r.Verdict, r.At)
	v.Reviews = append(v.Reviews, r)
	if verdict == ReviewNeedsUser && len(f.preparedImages) > 0 {
		v.DecisionAskKey = r.At.UTC().Format(time.RFC3339Nano)
		for _, p := range f.preparedImages {
			v.DecisionImages = append(v.DecisionImages, p)
		}
	}
	return true
}

func (b *Book) applyLeaderReview(ctx context.Context, tx *ledgerTx, in ReviewInput, close *ReviewClose, out *ReviewOutcome) bool {
	h := in.host
	t := in.facts.before
	v := tx.v
	f := in.facts
	verdict := f.verdict
	if verdict == ReviewAccepted && v.AutoReview != nil {
		inView := v.AutoReview.ViewInput(t.ID, time.Now().UTC())
		disposition := f.acceptDisposition
		if err := codereview.AcceptQualityRefusal(inView, v.AutoReview.Round, v.Round, disposition, f.reviewFallback); err != nil {
			out.autoReviewErr = err
			return false
		}
		out.autoDisposition = codereview.AcceptDispositionRecord(inView, v.AutoReview.Round, v.Round, disposition)
		if close != nil {
			close.expected.CheckTx = taskapp.AutoReviewAcceptTxCheck("", t.ID, t.CreatedAt, t.ReopenedAt, time.Time{},
				string(f.autoReviewID), f.autoReviewRound, f.autoTaskRound)
		}
	}
	if verdict == ReviewAccepted {
		if err := h.AcceptWriteRefusal(ctx, t, out.curOpen, v.ResumedAt, f.stopCheck); err != nil {
			out.resumedErr = err
			return false
		}
		if f.modelLed {
			out.criteriaErr = taskapp.ModelLedReviewCriteriaError(v.DoneWhen, f.note, f.givenChecks)
		} else {
			out.criteriaErr = taskapp.CompleteReviewCriteriaError(v.DoneWhen, f.givenChecks)
		}
		if out.criteriaErr == nil {
			out.criteriaErr = f.acceptedGaps.Recheck(f.givenChecks, f.givenNote, f.reason,
				h.AcceptanceGapDisposition(v.DoneWhen), acceptlanding.DeclinesGap)
		}
		if out.criteriaErr != nil {
			return false
		}
	}
	if verdict == ReviewRework {
		if blocked, safetyCap, count := v.ReworkBlockedWithLimit(f.reworkKind, f.modelLed, f.reworkCap); blocked {
			verdict = ReviewNeedsUser
			out.verdict = verdict
			out.over, out.overSafetyCap, out.overCount = true, safetyCap, count
		}
	}
	r := TaskReview{At: time.Now().UTC(), Verdict: verdict, Checks: f.checks, Note: f.note, Reason: f.reason,
		VerifiedDelivery: f.delivery, DeliveryVerification: f.reviewEvidence, AutoReviewDisposition: out.autoDisposition,
		EvidenceDetail: strings.TrimSpace(f.acceptedGaps.SkippedNote())}
	out.reviewedAt = r.At
	if verdict == ReviewAccepted && t.DoneAt == nil {
		r.UnconfirmedOwnerInstructions = v.UnconfirmedOwnerInstructions(t.Agents)
	}
	if verdict == ReviewRework {
		round, stalled := v.ApplyReworkAccounting(f.reworkKind)
		r.Round, r.ReworkKind, r.StalledReworkRounds, r.QualityDefect = round, f.reworkKind, stalled, f.qualityDefect
		r.Delivery = assistantwire.ManualRework{Attempt: newProjectHex(12), State: assistantwire.ReworkNotSent}
	}
	if verdict == ReviewAccepted && h.HasReceivedFindings(t.ID) {
		v.ApplyChecks(f.checks, r.At, "supervisor:"+f.reviewer)
	}
	v.State = verdict
	if verdict == ReviewAccepted || verdict == ReviewCancelled {
		v.ResumedAt = nil
	}
	v.DecideReview(r.Verdict, r.At)
	v.Reviews = append(v.Reviews, r)
	return true
}
