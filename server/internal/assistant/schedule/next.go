package schedule

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
)

// HasNext reports whether an enabled schedule task still owns a deferred run
// for its linked to-do. Exhausted until windows and completed one-offs do not.
func HasNext(t Task, now time.Time, loc *time.Location) bool {
	t.TodoID = strings.TrimSpace(t.TodoID)
	if t.TodoID == "" || !t.Enabled || t.Done() {
		return false
	}
	next := t.Next(now, loc)
	next = schedulebackoff.ClampNext(t.Enabled, next, t.FailureBackoffUntil, now)
	if next.IsZero() {
		return false
	}
	if t.Repeat != RepeatOnce && !t.Until.IsZero() && (!now.Before(t.Until) || !next.Before(t.Until)) {
		return false
	}
	return true
}
