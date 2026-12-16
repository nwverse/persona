package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
)

// relayInterruptsOwnerTurn reports whether a machine-generated relay/supervision
// delivery targeting to is forbidden from interrupting the owner's active turn
// under the owner-controlled relay_no_interrupt_owner_turn setting.
//
// The setting is off by default, so the legacy urgent-interject policy is
// unchanged. When on, even an authorized/quoted relay waits for the turn boundary:
// only the owner's own explicit Steer / Send-now reaches the node with a steer
// intent. The owner-turn gate is the same (#6394) A2A uses; it is armed when
// the owner speaks and released when the observed round ends.
func (s *Service) relayInterruptsOwnerTurn(ctx context.Context, to string) bool {
	if !s.relayNoInterruptOwnerTurn(ctx) {
		return false
	}
	return s.a2aOwnerTurnActive(to, time.Now())
}

// ownerTurnPreemptAllowed decides whether an interrupt-bearing A2A/relay request
// may preempt an active owner turn. With the setting on, no relay authorization
// (including an owner quote carried by a relay) overrides the gate; the owner's
// in-conversation Steer is not a relay and is never routed through this check.
func (s *Service) ownerTurnPreemptAllowed(ctx context.Context, to string, ownerAuthorized bool) bool {
	if !s.a2aOwnerTurnActive(to, time.Now()) {
		return true
	}
	if s.relayNoInterruptOwnerTurn(ctx) {
		return false
	}
	return relaypriority.CanPreemptOwnerTurn(ownerAuthorized)
}
