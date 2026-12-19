package turnfsm

// SendNowAction is the forced Send-Now decision (I4/#32423).
type SendNowAction string

const (
	// SendNowNoHead means there is no sendable head (caller reports no_head).
	SendNowNoHead SendNowAction = "no_head"
	// SendNowWake is the eligible in-turn steer: wake the native prompt.
	SendNowWake SendNowAction = "wake"
	// SendNowCancelAndAdmit cancels the held wait and lets the preserved FIFO
	// queue release its head as a fresh turn (the #32423 escape).
	SendNowCancelAndAdmit SendNowAction = "cancel_and_admit"
	// SendNowFallthroughCancel cancels a turn that is still inside runTurn; the
	// existing cancel path releases the queue pump.
	SendNowFallthroughCancel SendNowAction = "fallthrough_cancel"
	// SendNowRejectBusy is reserved for a conflict that cannot be safely
	// cancelled (no cancel capability / a hard terminal conflict).
	SendNowRejectBusy SendNowAction = "reject_busy"
)

// SendNowInput is the normalized runner state the runtime executor evaluates.
// The closure-heavy handoffEligible predicate is computed by the executor and
// passed as a boolean, exactly as the pure queue-drive context does.
type SendNowInput struct {
	HasHead         bool
	Waiting         bool
	FinishPending   bool
	Released        bool
	NativeOpen      bool
	HandoffEligible bool
	// CancelAvailable is false only when the held request cannot be cancelled
	// safely; that is the sole case allowed to keep a busy rejection.
	CancelAvailable bool
}

// SendNowDecision is the typed result.
type SendNowDecision struct {
	Action SendNowAction
	Reason string
}

// DecideSendNow encodes the sendNow branch matrix of
// integrations/antigravity/lib/runtime.js (the waiting/released gate at the
// sendNow tail). The #32423 correction: an open native prompt whose head is not
// handoff-eligible is NOT a permanent busy rejection when cancellation is
// available; it cancels the wait and the FIFO pump admits the preserved head.
func DecideSendNow(in SendNowInput) SendNowDecision {
	if !in.HasHead {
		return SendNowDecision{Action: SendNowNoHead, Reason: "no_sendable_head"}
	}
	// Mirror `runner.waiting && (!finishPending || released(runner.turn))`.
	if in.Waiting && (!in.FinishPending || in.Released) {
		if in.NativeOpen && !in.HandoffEligible {
			if !in.CancelAvailable {
				return SendNowDecision{Action: SendNowRejectBusy, Reason: "cancel_unavailable"}
			}
			return SendNowDecision{Action: SendNowCancelAndAdmit, Reason: "not_handoff_eligible_cancel_wait"}
		}
		return SendNowDecision{Action: SendNowWake, Reason: "handoff_eligible_steer"}
	}
	// Outside the waiting gate the runtime already cancels the active turn and
	// the queue pump advances (runtime.js sendNow tail).
	return SendNowDecision{Action: SendNowFallthroughCancel, Reason: "cancel_active_turn"}
}

// StopStatus is the closed session status vocabulary the StopGate understands.
// The node adapter maps proto.Status* into these constants so the kernel does
// not import the wire package.
type StopStatus string

const (
	StopStatusWorking StopStatus = "working"
	StopStatusBlocked StopStatus = "blocked"
	StopStatusDone    StopStatus = "done"
	StopStatusIdle    StopStatus = "idle"
	StopStatusOther   StopStatus = "other"
)

// StopReason is the typed StopGate outcome.
type StopReason string

const (
	StopAllow        StopReason = "allow_stop_background"
	StopDenyTurn     StopReason = "busy_reason_turn"
	StopDenyApproval StopReason = "busy_reason_approval"
)

// StopEvidence is the strongly typed evidence for the Go Stop decision.
type StopEvidence struct {
	Status StopStatus
	// ApprovalPending is true when an owner approval/question is waiting
	// (proto pending interactions or a Blocked status).
	ApprovalPending bool
	// ForegroundActive is positive evidence of a real foreground turn/step
	// (companion acp_active, an active turn tracker, running foreground work).
	ForegroundActive bool
	// BackgroundHeld is the explicit projection that Working is caused only by
	// background work/wait (BackgroundWorking or BackgroundWaiting).
	BackgroundHeld bool
}

// StopDecision is the gate result.
type StopDecision struct {
	Allow  bool
	Reason StopReason
}

// DecideStopBackground refines the old `Status == Working || Blocked` blanket
// refusal in node.stopAgyBackground (#32423 Go side).
//
// Fail-closed rules:
//   - a blocked/approval-waiting session is always refused (never interrupt a
//     question awaiting the owner);
//   - a Working session with positive foreground-active evidence is refused;
//   - a Working session WITHOUT a positive background-held projection is
//     refused (ambiguous => do not interrupt a possibly-live turn; this keeps
//     the #32474 safety and the existing node test green).
//
// The one new allow path is a Working session whose only hold is background
// work/wait (BackgroundHeld) and which has no active foreground step: the node
// forwards stop_background so the runtime cancels the wait and releases FIFO.
func DecideStopBackground(e StopEvidence) StopDecision {
	if e.ApprovalPending || e.Status == StopStatusBlocked {
		return StopDecision{Reason: StopDenyApproval}
	}
	switch e.Status {
	case StopStatusWorking:
		if e.ForegroundActive {
			return StopDecision{Reason: StopDenyTurn}
		}
		if e.BackgroundHeld {
			return StopDecision{Allow: true, Reason: StopAllow}
		}
		return StopDecision{Reason: StopDenyTurn}
	default:
		// Done/Idle/other already fall through to the stop_background RPC.
		return StopDecision{Allow: true, Reason: StopAllow}
	}
}
