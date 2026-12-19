package turnfsm

// SettleReason is the closed set of foreground-settle rejection codes. The
// values match the production selectForegroundCompletion / evaluateForegroundSettle
// reason strings in integrations/antigravity/src/turn-lifecycle.ts and
// src/turn-machine.ts so the Go decision and the TypeScript predicate speak the
// same vocabulary (the edge checker and TestSettleGate_MatchesProductionPredicate
// pin the correspondence).
type SettleReason string

const (
	SettleAllowed           SettleReason = ""
	SettleUnsettledOrNoBase SettleReason = "unsettled_or_no_base"
	SettleNotDue            SettleReason = "not_due"
	SettleNoCompletedReply  SettleReason = "no_completed_reply"
	SettleForegroundWork    SettleReason = "foreground_work_active"
	SettleStepUnaligned     SettleReason = "step_unaligned"
	SettleStreamMismatch    SettleReason = "stream_mismatch"
	SettleNoBGOrNativeIdle  SettleReason = "no_bg_or_native_idle"
	SettleCancelled         SettleReason = "cancelled"
	SettleFailed            SettleReason = "failed"
	SettlePendingDetach     SettleReason = "pending_detach"
	SettleCompaction        SettleReason = "compaction"
	SettleAlreadySettled    SettleReason = "already_settled"
)

// SettleLatch is the normalized subset of the TypeScript SettleLatch /
// TurnActivity that carries the cross-cycle settle guard.
type SettleLatch struct {
	// HasSettledIndex is true while the sticky bgSettledIndex latch is present.
	HasSettledIndex bool
	// SettledIndex is the latch step when HasSettledIndex.
	SettledIndex int
	// LatestPromptEndedAt is set when the latest prompt reply ended.
	HasLatestEnded bool
	LatestEndedAt  int64
	// ForegroundAt is the logical-clock anchor for the quiet/grace window.
	ForegroundAt int64
	// StreamingText is the current streamed foreground text.
	StreamingText string
	Cancelled     bool
	Failed        bool
	PendingDetach bool
	Compaction    bool
}

// CanSettle mirrors canSettle in turn-lifecycle.ts:152 and canSettleCycle in
// turn-machine.ts:90. The sticky latch and every terminal/guard flag block.
func CanSettle(l SettleLatch) bool {
	return !l.HasSettledIndex && !l.Failed && !l.Cancelled && !l.PendingDetach && !l.Compaction
}

// ForegroundWork is the normalized active-work evidence (thoughts + tools).
type ForegroundWork struct {
	ActiveThought    bool
	PendingThought   bool
	RunningToolCalls int
}

// Active reports whether foreground work is still running.
func (w ForegroundWork) Active() bool {
	return w.ActiveThought || w.PendingThought || w.RunningToolCalls > 0
}

// SettleEvidence is the transcript/timing evidence for one settle decision.
// Times are logical milliseconds supplied by the caller; the kernel reads no
// clock.
type SettleEvidence struct {
	Now        int64
	QuietMs    int64
	GraceMs    int64
	ForceAfter int64 // zero means no hard force deadline

	Work ForegroundWork

	// HasBase is false when turn.exportedBaseMax is undefined.
	HasBase bool
	// HasCompletedReply is the last relevant step being a completed reply.
	HasCompletedReply bool
	// LastCreatedMs is the parsed created_at of the last relevant step.
	LastCreatedMs int64
	// StepAligned is the alignedStep result (step > baseMax, branch and
	// explicit input count match). Computed by AlignedStep or supplied.
	StepAligned bool
	// StreamMatchesReply is the stream/reply agreement.
	StreamMatchesReply bool
	// FreshBackgroundTask is a background task started within the window.
	FreshBackgroundTask bool
	// NativeIdle is the native prompt reporting idle for the candidate step.
	NativeIdle bool
}

// SettleDecision is the strongly typed gate result.
type SettleDecision struct {
	Allowed bool
	Reason  SettleReason
}

// AlignedStep mirrors alignedStep (turn-lifecycle.ts:172): the candidate step
// must be an integer strictly past the cursor floor and the export must share
// the branch and explicit-input count.
func AlignedStep(lastStepIndex int, lastIsInteger bool, baseMax, inputCount, exportedInputs int, branch, exportedBranch string) bool {
	return lastIsInteger && lastStepIndex > baseMax && exportedBranch == branch && exportedInputs == inputCount
}

// SelectCompletion mirrors selectForegroundCompletion's decision order and
// reject codes (turn-lifecycle.ts:184-249). It is a pure decision: the caller
// supplies the transcript view and clock.
func SelectCompletion(l SettleLatch, e SettleEvidence) SettleDecision {
	// Hard selection gate: no base cursor or an un-settleable turn is the
	// exact #35511 stale-marker rejection (unsettled_or_no_base).
	if !e.HasBase || !CanSettle(l) {
		return SettleDecision{Reason: SettleUnsettledOrNoBase}
	}

	silence := e.Now - l.ForegroundAt
	latestEnded := l.HasLatestEnded
	fastDue := l.StreamingText != "" && silence >= e.GraceMs
	quietDue := e.ForceAfter != 0 || (e.QuietMs > 0 && silence >= e.QuietMs)
	if !latestEnded && !fastDue && !quietDue {
		return SettleDecision{Reason: SettleNotDue}
	}

	if !e.HasCompletedReply {
		return SettleDecision{Reason: SettleNoCompletedReply}
	}

	if e.Work.Active() && !(e.ForceAfter != 0 && e.LastCreatedMs > e.ForceAfter) {
		return SettleDecision{Reason: SettleForegroundWork}
	}

	if !e.StepAligned {
		return SettleDecision{Reason: SettleStepUnaligned}
	}

	// The quiet / latest-ended paths already waited long enough; the grace
	// fast path additionally needs stream agreement and a live background
	// task or native idle.
	if !quietDue && !latestEnded {
		if !e.StreamMatchesReply {
			return SettleDecision{Reason: SettleStreamMismatch}
		}
		if !e.FreshBackgroundTask && !e.NativeIdle {
			return SettleDecision{Reason: SettleNoBGOrNativeIdle}
		}
	}

	return SettleDecision{Allowed: true}
}

// EvaluateCycle mirrors evaluateForegroundSettle (turn-machine.ts:231) for the
// cycle-level gate, including the finer guard reasons. It is the predicate
// used by the property harness; SelectCompletion is the selection authority.
func EvaluateCycle(l SettleLatch, e SettleEvidence) SettleDecision {
	if l.Cancelled {
		return SettleDecision{Reason: SettleCancelled}
	}
	if l.Failed {
		return SettleDecision{Reason: SettleFailed}
	}
	if l.PendingDetach {
		return SettleDecision{Reason: SettlePendingDetach}
	}
	if l.Compaction {
		return SettleDecision{Reason: SettleCompaction}
	}
	if l.HasSettledIndex {
		return SettleDecision{Reason: SettleAlreadySettled}
	}

	silence := e.Now - l.ForegroundAt
	quietDue := e.QuietMs > 0 && silence >= e.QuietMs
	graceDue := e.GraceMs > 0 && silence >= e.GraceMs && l.StreamingText != ""
	latestEnded := l.HasLatestEnded
	forced := e.ForceAfter != 0
	if !latestEnded && !quietDue && !graceDue && !forced {
		return SettleDecision{Reason: SettleNotDue}
	}
	if e.Work.Active() {
		return SettleDecision{Reason: SettleForegroundWork}
	}
	if !e.HasCompletedReply {
		return SettleDecision{Reason: SettleNoCompletedReply}
	}
	if !e.StepAligned {
		return SettleDecision{Reason: SettleStepUnaligned}
	}
	if !quietDue && !latestEnded && !forced {
		if !e.StreamMatchesReply {
			return SettleDecision{Reason: SettleStreamMismatch}
		}
		if !e.FreshBackgroundTask && !e.NativeIdle {
			return SettleDecision{Reason: SettleNoBGOrNativeIdle}
		}
	}
	return SettleDecision{Allowed: true}
}
