package assistant

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	InterruptCodeTurnChanged    = "segment_turn_changed"
	InterruptCodeTurnUnverified = "segment_turn_unverified"
	InterruptCodeConfirmExpired = "segment_confirmation_expired"
	InterruptCodeInteraction    = "segment_interaction_pending"
	InterruptCodeBackground     = "segment_background_work"
	InterruptCodeBusy           = assistantwire.CodeConversationBusy
	InterruptCodeUnknown        = "segment_interrupt_unconfirmed"
)

// InterruptRefusal is the portable refusal code; the zero value is no
// refusal. It has no exported fields.
type InterruptRefusal struct{ code string }

// NewInterruptRefusal builds a refusal from its wire code.
func NewInterruptRefusal(code string) InterruptRefusal {
	return InterruptRefusal{code: code}
}

// InterruptNoRefusal reports an interrupt that can proceed.
func InterruptNoRefusal() InterruptRefusal { return InterruptRefusal{} }

// InterruptTurnChanged reports a turn other than the confirmed one, or none.
func InterruptTurnChanged() InterruptRefusal {
	return InterruptRefusal{InterruptCodeTurnChanged}
}

// InterruptTurnUnverified reports a turn identity the node cannot confirm.
func InterruptTurnUnverified() InterruptRefusal {
	return InterruptRefusal{InterruptCodeTurnUnverified}
}

// InterruptConfirmExpired reports a confirmation past its time.
func InterruptConfirmExpired() InterruptRefusal {
	return InterruptRefusal{InterruptCodeConfirmExpired}
}

// InterruptInteraction reports a turn waiting on an interaction.
func InterruptInteraction() InterruptRefusal {
	return InterruptRefusal{InterruptCodeInteraction}
}

// InterruptBackground reports a turn with background work running.
func InterruptBackground() InterruptRefusal {
	return InterruptRefusal{InterruptCodeBackground}
}

// InterruptBusy reports a conversation busy with something else.
func InterruptBusy() InterruptRefusal {
	return InterruptRefusal{InterruptCodeBusy}
}

// InterruptUnknown reports an interrupt whose outcome could not be confirmed.
func InterruptUnknown() InterruptRefusal {
	return InterruptRefusal{InterruptCodeUnknown}
}

// Code returns the wire code.
func (r InterruptRefusal) Code() string { return r.code }

// Refused reports whether r refuses the interrupt (any value but none).
func (r InterruptRefusal) Refused() bool { return r.code != "" }

// MarshalJSON writes the reason as the wire string.
func (r InterruptRefusal) MarshalJSON() ([]byte, error) { return json.Marshal(r.code) }

// InterruptRowSubagentRunning reports whether a runtime row has a running
// subagent.
func InterruptRowSubagentRunning(row proto.Session) bool {
	return slices.ContainsFunc(row.Subagents, func(s proto.Subagent) bool { return s.Running })
}
