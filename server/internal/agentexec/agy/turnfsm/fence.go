package turnfsm

import "time"

// EvidenceFence is the pure digest/sequence/time + invocation-window fence
// behind the Go NativeTurnVerified projection (server/internal/node/agyturn.go).
// It is a 1:1 extraction of the acceptance conjunction so the node adapter and
// the idempotency property test share one decision.
type EvidenceFence struct {
	// Conversation is the conversation the row currently belongs to.
	Conversation string
	// ReportConversation is the conversation the hook report names.
	ReportConversation string
	// InputDigest is the digest derived from the transcript turn.
	InputDigest string
	// ReportDigest is the prompt digest carried by the native report.
	ReportDigest string
	// InputSeq is the explicit-input ordinal of the turn evidence.
	InputSeq int
	// InputAt is when the input was observed.
	InputAt time.Time
	// ReportAt is when the native report was emitted.
	ReportAt time.Time
	// InvocationSteps is the report's invocation step ceiling.
	InvocationSteps int
	// LastSeq is the last transcript step ordinal.
	LastSeq int
}

// Accepts reports whether the report is current and aligned with the transcript
// evidence. Every condition is the production fence conjunction.
func (f EvidenceFence) Accepts() bool {
	if f.Conversation != f.ReportConversation {
		return false
	}
	if f.InputDigest == "" || f.ReportDigest != f.InputDigest {
		return false
	}
	if f.InputSeq == 0 || f.InputAt.IsZero() || f.InputAt.After(f.ReportAt) {
		return false
	}
	if f.InvocationSteps < f.InputSeq || f.InvocationSteps > f.LastSeq {
		return false
	}
	return true
}

// Native status/event constants mirror proto.StatusWorking/StatusDone and the
// agy hook event names; kept as strings here so the kernel needs no wire import.
const (
	NativeStatusWorking = "working"
	NativeStatusDone    = "done"

	NativeEventPreInvocation = "PreInvocation"
	NativeEventStop          = "Stop"
)

// NativeVerdictInput is the status-dependent verification computation that
// follows the fence acceptance in agyturn.go.
type NativeVerdictInput struct {
	Fence EvidenceFence
	// Status is NativeStatusWorking or NativeStatusDone.
	Status string
	// Event is the report event name.
	Event string
	// ReportSettled is the Stop report's fully-idle/settled flag.
	ReportSettled bool
	FinalSeq      int
	CancelledSeq  int
	ReplyAt       time.Time
}

// NativeTurnVerified computes the stable NativeTurnVerified value for one
// report/evidence pair. The same input always yields the same answer (the
// idempotency property under test); a rejected fence yields false.
func NativeTurnVerified(in NativeVerdictInput) bool {
	if !in.Fence.Accepts() {
		return false
	}
	switch in.Status {
	case NativeStatusWorking:
		return in.Event == NativeEventPreInvocation &&
			in.FinalSeq <= in.Fence.InvocationSteps &&
			in.CancelledSeq <= in.Fence.InvocationSteps
	case NativeStatusDone:
		return in.Event == NativeEventStop &&
			in.ReportSettled &&
			in.FinalSeq > in.Fence.InvocationSteps &&
			!in.ReplyAt.IsZero() &&
			!in.ReplyAt.After(in.Fence.ReportAt)
	default:
		return false
	}
}
