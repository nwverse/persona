package rolepipeline

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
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
	return manualNudgeStage(p) && !factsBlockAuto(facts) && !facts.SessionActive && facts.ReceiptMissing
}

// Charge observations against their own backoff. Once the reminder may be
// inside the device, an unavailable echo never exhausts the send budget.
func prepareManualNudge(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp, facts TaskFacts, now time.Time) error {
	op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
	if recoveryTargetMatches(p, *op) && (op.NudgeSubmitted || op.NudgeChecks < receiptNudgeAttemptsMax) {
		op.NudgeChecks = min(op.NudgeChecks+1, receiptNudgeAttemptsMax)
		op.NudgeRetryAt = now.Add(ReceiptNudgeDelay * time.Duration(op.NudgeChecks))
		if op.NudgeSubmitted || manualNudgeAllowed(p, facts) {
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
	op.DeliveredAt, op.DeliveredSession, op.NudgeRetryAt = now, op.SessionID, time.Time{}
	p.State = manualNudgeState(p)
	p.ReceiptNudge = manualReminder(*op, now)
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
	method := assistantwire.DeviceSessionSend
	if op.NudgeSubmitted {
		read, cancel := context.WithTimeout(ctx, 8*time.Second)
		var echo proto.SessionEchoStatus
		err := h.Call(read, string(op.MachineID), proto.MethodSessionEchoStatus, proto.SessionEchoParams{
			SessionID: wireids.SessionID(op.SessionID), ClientMsgID: wireids.ClientMsgID(op.EffectKey),
		}, &echo)
		cancel()
		if err != nil {
			return err
		}
		switch echo.State {
		case proto.EchoSeen:
			return settleManualNudge(ctx, h, op, now)
		case proto.EchoKnownUnseen:
			if op.NudgeAttempts >= receiptNudgeAttemptsMax {
				return errRecoveryStale
			}
			method = proto.MethodSessionSendUnseen
		default:
			return recoveryInProgressErr(lang)
		}
	}
	source, ok := h.(SessionSource)
	if !ok {
		return ErrTaskFactsUnavailable
	}
	facts := taskFactsOf(h, ctx)
	sessions, known := source.StageSessions(ctx, p)
	facts.observeReceipt(p, sessions, now)
	if facts.ReadFailed || !known || facts.receiptUnknown {
		return ErrTaskFactsUnavailable
	}
	if !manualNudgeAllowed(p, facts) {
		return errRecoveryStale
	}
	// Session reads can block on a remote machine. Recheck the original
	// lease after the read in case the operation was superseded meanwhile.
	p, err = h.Load(ctx)
	if err != nil {
		return err
	}
	claim = manualNudgeClaim(p, op, now)
	if !h.On(ctx) || claim == nil {
		return errRecoveryStale
	}
	ss, _ := StageSessionFor(p, p.Current)
	claim.NudgeSubmitted = true
	claim.NudgeAttempts++
	op.NudgeAttempts = claim.NudgeAttempts
	p, err = h.Save(ctx, p, p.Revision, now)
	if err != nil {
		return err
	}
	delivered, err := sendReceiptReminder(ctx, h, p, ss, manualReminder(op, now), lang, method)
	if err != nil {
		return err
	}
	if !delivered {
		return recoveryInProgressErr(lang)
	}
	return settleManualNudge(ctx, h, op, now)
}

func settleManualNudge(ctx context.Context, h DeliveryHost, op assistantwire.RolePipelineRecoveryOp, now time.Time) error {
	_, _, err := Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(next *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, next, expected, at)
		}, now, func(next *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			err := confirmManualNudge(next, op, now)
			return assistantwire.RolePipelineDecision{}, err == nil, err
		})
	return err
}
