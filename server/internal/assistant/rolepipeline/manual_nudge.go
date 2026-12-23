package rolepipeline

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A pending manual reminder owns its message key. Automatic timers must
// not replace it while the device might still accept the same message.
func pendingManualNudge(p *assistantwire.RolePipeline) bool {
	for _, op := range p.RecoveryOps {
		if op.Action == assistantwire.RolePipelineRecoveryActionNudgeReceipt && op.Pending && !op.Stale && op.DeliveredAt.IsZero() {
			return true
		}
	}
	return false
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

func (facts *taskFacts) observeReceipt(p *assistantwire.RolePipeline, sessions []proto.Session, now time.Time) {
	facts.ReceiptMissing, facts.receiptUnknown = false, false
	if !manualNudgeStage(p) {
		return
	}
	// An escalation is still a block until the device acknowledges a
	// reminder. Only the observation sees the prior active state.
	active := *p
	active.State = manualNudgeState(p)
	facts.receiptUnknown = len(matchedStageSessions(&active, sessions)) == 0
	facts.ReceiptMissing = ObserveSessions(&active, sessions, now) == assistantwire.RolePipelineEffectiveStateReceiptMissing
}

func manualNudgeAllowed(p *assistantwire.RolePipeline, facts TaskFacts) bool {
	return manualNudgeStage(p) && !pendingAutomaticNudge(p) && !factsBlockAuto(facts) && !facts.SessionActive && facts.ReceiptMissing
}

func manualNudgeAwaitingReceipt(op *assistantwire.RolePipelineRecoveryOp) bool {
	return op.NudgeDelivery.AwaitingReceipt() || op.NudgeDelivery == "" && op.NudgeSubmitted
}

func manualNudgeExhausted(op *assistantwire.RolePipelineRecoveryOp) bool {
	return op.NudgeDelivery == proto.SessionDeliveryRejected ||
		!manualNudgeAwaitingReceipt(op) && (op.NudgeChecks >= receiptNudgeAttemptsMax || op.NudgeAttempts >= receiptNudgeAttemptsMax)
}

// Charge observations against their own backoff. Once the reminder may be
// inside the device, an unavailable echo never exhausts the send budget.
func prepareManualNudge(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp, facts TaskFacts, now time.Time) error {
	op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
	if recoveryTargetMatches(p, *op) && !manualNudgeExhausted(op) {
		if manualNudgeAwaitingReceipt(op) {
			op.NudgeRetryAt = now.Add(ReceiptNudgeDelay * time.Duration(max(1, op.NudgeAttempts)))
			return nil
		}
		op.NudgeChecks++
		op.NudgeRetryAt = now.Add(ReceiptNudgeDelay * time.Duration(op.NudgeChecks))
		if manualNudgeAllowed(p, facts) {
			return nil
		}
		if (facts.ReadFailed || facts.receiptUnknown && !factsBlockAuto(facts)) && op.NudgeChecks < receiptNudgeAttemptsMax {
			return ErrTaskFactsUnavailable
		}
	}
	op.Pending, op.Stale, op.NudgeRetryAt = false, true, time.Time{}
	return errRecoveryStale
}

func manualNudgeClaim(p *assistantwire.RolePipeline, expected assistantwire.RolePipelineRecoveryOp, now time.Time) *assistantwire.RolePipelineRecoveryOp {
	idx := recoveryOpIndex(p, expected)
	if idx < 0 || !recoveryTargetMatches(p, expected) {
		return nil
	}
	op := &p.RecoveryOps[idx]
	if !op.Pending || op.Stale || !op.DeliveredAt.IsZero() || op.ClaimedAt.IsZero() ||
		!op.ClaimedAt.Equal(expected.ClaimedAt) || !now.Before(op.ClaimUntil) || op.NudgeAttempts != expected.NudgeAttempts {
		return nil
	}
	return op
}

func manualReminder(op assistantwire.RolePipelineRecoveryOp, now time.Time) *assistantwire.RolePipelineReceiptNudge {
	return &assistantwire.RolePipelineReceiptNudge{
		StageIndex: op.StageIndex, Round: op.ReworkRounds + 1, MachineID: op.MachineID, SessionID: op.SessionID,
		Count: 1, Max: ReceiptNudgeMax, Attempts: op.NudgeAttempts, LastKey: op.EffectKey,
		LastAt: now, NextAt: now.Add(ReceiptNudgeDelay),
	}
}

func confirmManualNudge(p *assistantwire.RolePipeline, expected assistantwire.RolePipelineRecoveryOp, now time.Time) error {
	op := manualNudgeClaim(p, expected, now)
	if op == nil {
		return errRecoveryStale
	}
	op.NudgeDelivery = proto.SessionDeliveryDelivered
	op.DeliveredAt, op.DeliveredSession, op.NudgeRetryAt = now, op.SessionID, time.Time{}
	p.State = manualNudgeState(p)
	p.ReceiptNudge = manualReminder(*op, now)
	p.ReceiptNudge.Delivery = proto.SessionDeliveryDelivered
	p.ReceiptNudge.SentAt, p.UpdatedAt = now, now
	return nil
}

func sendManualReceiptNudge(ctx context.Context, h DeliveryHost, op assistantwire.RolePipelineRecoveryOp, lang string, now time.Time) error {
	p, err := h.Load(ctx)
	if err != nil {
		return err
	}
	claim := manualNudgeClaim(p, op, now)
	if !h.On(ctx) || claim == nil {
		return errRecoveryStale
	}
	retryUnseen := op.NudgeRetryUnseen
	if manualNudgeAwaitingReceipt(&op) {
		state := op.NudgeDelivery
		if state == "" {
			// Legacy submissions could include an accepted queue entry.
			state = proto.SessionDeliveryQueued
		}
		status, err := probeReceiptReminder(ctx, h, manualReminder(op, now), state)
		if err != nil {
			return err
		}
		switch status {
		case proto.SessionDeliveryDelivered:
			return recordManualNudge(ctx, h, op, now, status, true)
		case proto.SessionDeliveryNotSent:
			if op.NudgeAttempts >= receiptNudgeAttemptsMax {
				return errRecoveryStale
			}
			retryUnseen = true
		default:
			return recoveryInProgressErr(lang)
		}
	}
	source, ok := h.(SessionSource)
	if !ok {
		return ErrTaskFactsUnavailable
	}
	claim.NudgeSubmitted, claim.NudgeRetryUnseen = true, retryUnseen
	claim.NudgeDelivery = proto.SessionDeliverySubmitted
	claim.NudgeAttempts++
	op = *claim
	p, err = h.Save(ctx, p, p.Revision, now)
	if err != nil {
		return err
	}
	check := func() (*assistantwire.RolePipeline, error) {
		sessions, known := source.StageSessions(ctx, p)
		cur, err := h.Load(ctx)
		if err != nil {
			return nil, err
		}
		if !h.On(ctx) || manualNudgeClaim(cur, op, now) == nil {
			return nil, errRecoveryStale
		}
		facts := taskFactsOf(h, ctx)
		facts.observeReceipt(cur, sessions, now)
		if facts.ReadFailed || !known || facts.receiptUnknown {
			return nil, ErrTaskFactsUnavailable
		}
		if !manualNudgeAllowed(cur, facts) {
			return nil, errRecoveryStale
		}
		return cur, nil
	}
	cur, err := check()
	if err != nil {
		if saveErr := recordManualNudge(context.WithoutCancel(ctx), h, op, now, proto.SessionDeliveryNotSent, false); saveErr != nil {
			return saveErr
		}
		return err
	}
	ss, _ := StageSessionFor(cur, cur.Current)
	status, sendErr := sendReceiptReminder(ctx, h, cur, ss, manualReminder(op, now), lang, retryUnseen)
	if err := recordManualNudge(context.WithoutCancel(ctx), h, op, now, status, true); err != nil {
		return err
	}
	return reminderOutcome(status, sendErr, lang)
}

func recordManualNudge(ctx context.Context, h DeliveryHost, op assistantwire.RolePipelineRecoveryOp, now time.Time, status proto.SessionDeliveryState, attempted bool) error {
	_, _, err := Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(next *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, next, expected, at)
		}, now, func(next *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			if status == proto.SessionDeliveryDelivered {
				err := confirmManualNudge(next, op, now)
				return assistantwire.RolePipelineDecision{}, err == nil, err
			}
			claim := manualNudgeClaim(next, op, now)
			if claim == nil {
				return assistantwire.RolePipelineDecision{}, false, errRecoveryStale
			}
			claim.NudgeDelivery = status
			claim.NudgeSubmitted = status != proto.SessionDeliveryNotSent && status != proto.SessionDeliveryRejected
			if !attempted {
				claim.NudgeAttempts--
				return assistantwire.RolePipelineDecision{}, true, nil
			}
			if manualNudgeExhausted(claim) {
				claim.NudgeRetryAt = time.Time{}
			} else {
				claim.NudgeRetryAt = now.Add(ReceiptNudgeDelay * time.Duration(claim.NudgeAttempts))
			}
			return assistantwire.RolePipelineDecision{}, true, nil
		})
	return err
}
