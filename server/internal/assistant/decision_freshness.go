package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// todoDecisionWaitingSince is when a row's current owner wait began, mirroring the web Overview's
// decisionSinceAt: the ask's asked_at, the latest supervision review, else creation for an ask to-do.
// false means the row is not an owner decision/verification row.
func todoDecisionWaitingSince(t listedTodo) (time.Time, bool) {
	if a := t.Ask; a != nil && !a.AskedAt.IsZero() {
		return a.AskedAt, true
	}
	if t.Supervision != nil {
		for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
			if at := t.Supervision.Reviews[i].At; !at.IsZero() {
				return at, true
			}
		}
	}
	if isAskTodo(t.ID) {
		return t.CreatedAt, true
	}
	return time.Time{}, false
}

// whyOwnerFromCardSource restores the decision risk class the ask_user card carried before it expired into
// a question-to-do. Hydration needs it for the overview digest's hard hints and the web's detail-review gate.
func whyOwnerFromCardSource(src string) string {
	switch src {
	case cardDecisionOutward:
		return "visible_to_others"
	case cardDecisionIrreversible, cardPlanMoney:
		return "irreversible"
	case cardDecisionOwnerKnows:
		return "only_owner_knows"
	case cardDecisionDirection:
		return "priority"
	}
	return ""
}

// keep the shared rule reachable from tests and callers in this package without importing assistantwire directly.
func decisionFreshness(state assistantwire.OverviewLifecycleState, expiresAt, since time.Time, waiting bool, now time.Time) (assistantwire.TodoFreshnessGroup, string) {
	return assistantwire.DecisionFreshness(state, expiresAt, since, waiting, now)
}
