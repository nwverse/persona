package agentwait

import "bytes"

// DefaultReplyWakeFacts are the only facts the root package gathers before
// choosing the omitted reply_wake default. The facts stay primitive so the
// decision is table-testable without the Service, the task ledger or the hub.
type DefaultReplyWakeFacts struct {
	omitted    bool
	handoff    bool
	supervised bool
	setting    string
	mode       string
	parked     bool
	nativeLoop bool
}

// NewDefaultReplyWakeFacts builds the primitive facts gathered by the root package.
func NewDefaultReplyWakeFacts(omitted, handoff, supervised bool, setting, mode string, parked, nativeLoop bool) DefaultReplyWakeFacts {
	return DefaultReplyWakeFacts{
		omitted:    omitted,
		handoff:    handoff,
		supervised: supervised,
		setting:    setting,
		mode:       mode,
		parked:     parked,
		nativeLoop: nativeLoop,
	}
}

// WithSupervisedTask records whether the task is supervised by the sender and whether it is parked.
func (f DefaultReplyWakeFacts) WithSupervisedTask(supervised, parked bool) DefaultReplyWakeFacts {
	f.supervised = supervised
	f.parked = parked
	return f
}

// ResolveDefaultReplyWake chooses the policy for a send that omitted reply_wake.
// applied is false when the default must not be used: an explicit reply_wake, a
// handoff or a target without a supervised task. When no other terminal signal
// can bring the supervisor back, the setting is forced back to immediate: the
// supervision mode off suppresses every automatic message, and a parked native
// loop may keep the park and stop without review/idle or a parked_due until its
// wait ends. Explicit reply_wake values are resolved by ParseReplyWake and never
// reach this function, so their semantics are unchanged.
func ResolveDefaultReplyWake(facts DefaultReplyWakeFacts) (ReplyWakePolicy, bool) {
	if !facts.omitted || facts.handoff || !facts.supervised {
		return NewReplyWakePolicy(ReplyWakeImmediate), false
	}
	if facts.mode == SupervisionModeOff {
		return NewReplyWakePolicy(ReplyWakeImmediate), true
	}
	if facts.parked && facts.nativeLoop {
		return NewReplyWakePolicy(ReplyWakeImmediate), true
	}
	return DefaultPolicy(facts.setting), true
}

// SupervisionModeOff is the settings value that suppresses every automatic
// supervision signal (supervise_switch.go). It is duplicated here as a constant
// because the root package owns the mode mapping; the decision stays pure.
const SupervisionModeOff = "off"

// ReplyWakeOmitted reports whether raw is empty or the JSON null literal.
func ReplyWakeOmitted(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

// ReceiptNote explains how an ordinary reply reaches the sender. Immediate
// stays silent to keep the long-standing receipt byte-for-byte; only a
// deferred or suppressed policy adds a line. When the policy came from the
// default setting rather than an explicit reply_wake, it names the advanced
// send that can force immediate wake-up.
func ReceiptNote(policy ReplyWakePolicy, omitted bool) string {
	switch policy.Mode() {
	case ReplyWakeDeferred:
		note := "Its reply batch is held for the fixed merge window, then wakes you."
		if omitted {
			note += " To wait for this answer immediately, send via agent_send_advanced with reply_wake mode immediate."
		}
		return note
	case ReplyWakeNone:
		note := "Its reply will not wake you; read it with agent_read."
		if omitted {
			note += " To be woken for this answer, send via agent_send_advanced with reply_wake mode immediate."
		}
		return note
	default:
		return ""
	}
}
