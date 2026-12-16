package relaypriority

// OwnerTurnPreemptAllowed decides whether a machine-generated relay/A2A
// interrupt may preempt the owner's currently active turn (#33479).
//
//   - With no active owner turn, preemption is allowed by the existing rules.
//   - With the owner-turn guard enabled, no relay authorization (not even an
//     owner quote carried by a relay) overrides the gate; only the owner's own
//     explicit Steer/Send-now reaches the node outside this check.
//   - With the guard off, the legacy policy stands: only verified owner
//     authorization (an owner quote / owner device) may preempt.
func OwnerTurnPreemptAllowed(guardOn, ownerTurnActive, ownerAuthorized bool) bool {
	if !ownerTurnActive {
		return true
	}
	if guardOn {
		return false
	}
	return CanPreemptOwnerTurn(ownerAuthorized)
}

// SuppressInterject reports whether a relay message's interject intent must be
// dropped for the owner-turn guard. Owner card answers keep their intent: they
// are the owner's own answer to a pending card, not a machine relay.
func SuppressInterject(guardOn, ownerTurnActive, interject, owner bool) bool {
	return interject && !owner && guardOn && ownerTurnActive
}
