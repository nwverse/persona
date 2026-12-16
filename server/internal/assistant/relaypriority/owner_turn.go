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

// RelayInterjectParam resolves the explicit interject_background value a relay
// must carry to the node call layer, re-evaluating the guard at send time (the
// gate can arm in the gap between digest construction and the send). The
// second return is false when the caller should leave the parameter unset so
// the legacy interject_background setting keeps its existing default fallback.
// A non-owner relay under the guard on an active turn is always sent with an
// explicit false: otherwise the call layer would re-inject true from the
// unrelated legacy interject_background switch and revive the interrupt the
// guard removed (#33479). Owner-authored deliveries keep their existing behavior.
func RelayInterjectParam(interject, owner, guardOn, ownerTurnActive bool) (value bool, set bool) {
	if owner {
		if interject {
			return true, true
		}
		return false, false
	}
	if guardOn && ownerTurnActive {
		return false, true
	}
	if interject {
		return true, true
	}
	return false, false
}
