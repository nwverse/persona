package supervisequeue

import (
	"strings"
	"time"
)

const (
	PendingReviewNudgeAfter      = 2 * time.Hour
	PendingReviewNudgePrefix     = "review_nudge@"
	PendingReviewMainNudgePrefix = "review_nudge_main@"
)

// PendingReviewNudgeKey returns the per-round deduplication key for the 2-hour
// supervisor light nudge (and the sole reminder when Main is already the supervisor).
func PendingReviewNudgeKey(since time.Time) string {
	return PendingReviewNudgePrefix + since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// PendingReviewMainNudgeKey returns the per-round deduplication key for the SLA
// main-conversation reminder when another supervisor has not reviewed the task.
func PendingReviewMainNudgeKey(since time.Time) string {
	return PendingReviewMainNudgePrefix + since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// PendingReviewMain reports whether g is a pending-review SLA reminder routed
// directly to the main conversation.
func (g Signal) PendingReviewMain() bool {
	return g.Kind == SigReviewNudge && g.To != "" && strings.HasPrefix(g.Key, PendingReviewMainNudgePrefix)
}

// PlanPendingReviewNudge decides whether a pending_review task waiting since
// should emit a review_nudge signal at now under slaHours (0 disables all
// pending-review reminders).
//
// Invariants:
//   - slaHours <= 0: never reminds supervisor or main.
//   - age < min(2h, sla/2): too early, no reminder.
//   - min(2h, sla/2) <= age < sla: light reminder to the task's supervisor
//     (Key = review_nudge@<since>, normal routing).
//   - age >= sla:
//   - If supervisor is already Main (or mainConv/supervisor is empty): reuse
//     the same Key = review_nudge@<since> so Main is reminded at most once
//     per pending_review round across repeated scans and restarts.
//   - Otherwise: send one reminder to mainConv with Recipient = supervisor
//     and Key = review_nudge_main@<since>.
func PlanPendingReviewNudge(todoID string, since, now time.Time, slaHours int, mainConv, supervisor string) (Signal, bool) {
	if slaHours <= 0 || since.IsZero() {
		return Signal{}, false
	}
	sla := time.Duration(slaHours) * time.Hour
	nudgeAfter := min(PendingReviewNudgeAfter, sla/2)
	age := now.Sub(since)
	if age < nudgeAfter {
		return Signal{}, false
	}
	minutes := int(age.Minutes())
	if age < sla || mainConv == "" || supervisor == "" || supervisor == mainConv {
		return Signal{
			Todo:    todoID,
			Kind:    SigReviewNudge,
			Key:     PendingReviewNudgeKey(since),
			Minutes: minutes,
		}, true
	}
	return Signal{
		Todo:      todoID,
		Kind:      SigReviewNudge,
		To:        mainConv,
		Recipient: supervisor,
		Key:       PendingReviewMainNudgeKey(since),
		Minutes:   minutes,
	}, true
}
