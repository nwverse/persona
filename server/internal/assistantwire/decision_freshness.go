package assistantwire

import "time"

// TodoFreshnessGroup is the server-owned freshness group of an open owner decision.
type TodoFreshnessGroup string

const (
	TodoFreshnessCurrent TodoFreshnessGroup = "current"
	TodoFreshnessRecheck TodoFreshnessGroup = "recheck"
)

// DecisionNeedsRecheckAfter is how long an unanswered question may stay in the routine needs_recheck
// state (the first lifecycle review) before the UI and digest demote it to the collapsed recheck group.
// The lifecycle sweep itself never closes anything on time alone.
const DecisionNeedsRecheckAfter = 48 * time.Hour

// DecisionFreshness returns the freshness group and stable reason for an open owner decision at now.
// waiting says the row waits on the owner; waitingSince is when that wait began (the ask's asked_at or
// the row's creation time). The rule is shared by the todo API and the overview digest so every client
// sees the same group.
func DecisionFreshness(state OverviewLifecycleState, expiresAt, waitingSince time.Time, waiting bool, now time.Time) (TodoFreshnessGroup, string) {
	switch state {
	case OverviewLifecycleExpired, OverviewLifecycleRecipientInvalid:
		return TodoFreshnessRecheck, "lifecycle_state"
	}
	if !expiresAt.IsZero() && !expiresAt.After(now) {
		return TodoFreshnessRecheck, "source_expired"
	}
	if waiting && !waitingSince.IsZero() && now.After(waitingSince) {
		age := now.Sub(waitingSince)
		if state == OverviewLifecycleNeedsRecheck && age >= DecisionNeedsRecheckAfter {
			return TodoFreshnessRecheck, "needs_recheck_age"
		}
		if age >= OverviewRecheckAfter {
			return TodoFreshnessRecheck, "aged"
		}
	}
	return TodoFreshnessCurrent, ""
}

// DecisionFreshnessNextChange is the earliest future moment at which DecisionFreshness's group or
// reason can change for the same row, or the zero time when nothing time-based changes it. Cached
// list replies and revisions use it so an aging decision flips from current to recheck on time.
func DecisionFreshnessNextChange(state OverviewLifecycleState, expiresAt, waitingSince time.Time, now time.Time, waiting bool) time.Time {
	if !waiting || state == OverviewLifecycleExpired || state == OverviewLifecycleRecipientInvalid {
		return time.Time{}
	}
	var next time.Time
	add := func(at time.Time) {
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	add(expiresAt)
	if !waitingSince.IsZero() {
		if state == OverviewLifecycleNeedsRecheck {
			add(waitingSince.Add(DecisionNeedsRecheckAfter))
		}
		add(waitingSince.Add(OverviewRecheckAfter))
	}
	return next
}
