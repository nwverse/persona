package gates

import "slices"

// QueuePolicy is what a write to a planned start's saved queue entry needs besides the entry being unchanged.
type QueuePolicy struct{ queuePolicy int }

// QueueCAS needs nothing more.
func QueueCAS() QueuePolicy { return QueuePolicy{} }

// QueueOwnerStart needs a plan the owner started.
func QueueOwnerStart() QueuePolicy { return QueuePolicy{queuePolicy: 1} }

// QueueQuotaStart claims a start that waited for a gateway quota.
func QueueQuotaStart() QueuePolicy { return QueuePolicy{queuePolicy: 2} }

// QueueDispatch also takes the to-do's dispatch gate.
func QueueDispatch() QueuePolicy { return QueuePolicy{queuePolicy: 3} }

// QueueReconnectWait needs the same start attempt.
func QueueReconnectWait() QueuePolicy { return QueuePolicy{queuePolicy: 4} }

// Admits reports whether the policy lets a write replace the saved entry: sameEntry is whether the entry is still the
// one the writer read, ownerStarted whether the saved plan was started by the owner, and sameSettlement whether the
// saved start attempt is the writer's.
func (p QueuePolicy) Admits(sameEntry, ownerStarted, sameSettlement bool) bool {
	return sameEntry && (p != QueueOwnerStart() || ownerStarted) && (p != QueueReconnectWait() || sameSettlement)
}

// RequestClaimPolicy is the policy that claims a request-gated start.
func RequestClaimPolicy(ownerStarted bool) QueuePolicy {
	if ownerStarted {
		return QueueOwnerStart()
	}
	return QueueDispatch()
}

// RequestWaitPolicy is the policy that puts a request-gated start back in its queue: the owner-start one rejects a
// plan that was released automatically.
func RequestWaitPolicy(ownerStarted bool) QueuePolicy {
	if ownerStarted {
		return QueueOwnerStart()
	}
	return QueueCAS()
}

// NextRequestStep decides what an attempt to claim a request-gated start does, from the saved entry (its key, whether
// it is claimed and the blockers it shows) and the blockers there are now: claim the entry, queue it again with the
// pieces it waits for now, or neither when it is claimed already or still shows the same wait.
func NextRequestStep(key string, claimed bool, shown, blockers []string) (claim, requeue bool) {
	if claimed {
		return false, false
	}
	if len(blockers) == 0 {
		return true, false
	}
	return false, key != RequestGateKey || !slices.Equal(shown, blockers)
}
