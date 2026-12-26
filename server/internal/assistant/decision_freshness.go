package assistant

import (
	"time"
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
