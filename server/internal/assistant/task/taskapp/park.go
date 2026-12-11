package taskapp

import "time"

const parkedState = "parked"

// RestoreParkAfterSideTurn restores the park ended by this stretch and stamps its original review.
// A repeated judgment still clears the side-turn check without rewriting the ledger.
func RestoreParkAfterSideTurn(state *string, until, work, now time.Time, endedAt, restoredAt *time.Time, blocked bool) (changed, absorb bool) {
	if blocked || !now.Before(until) {
		return false, false
	}
	switch *state {
	case parkedState:
		return false, endedAt.IsZero() && !restoredAt.IsZero() && !restoredAt.Before(work)
	case "", "rework":
		if endedAt.IsZero() || endedAt.Before(work) {
			return false, false
		}
		*state, *endedAt, *restoredAt = parkedState, time.Time{}, now.UTC()
		return true, true
	default:
		return false, false
	}
}
