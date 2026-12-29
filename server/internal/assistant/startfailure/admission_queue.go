package startfailure

import (
	"bytes"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/i18n"
	"time"
)

// ReleasedDeadline pulls forward legacy max-wait claims and prerequisite
// waits. A reconnect deadline limits the lifetime of a node receipt.
func ReleasedDeadline(next, now time.Time, interval time.Duration, reconnect, blocker bool) time.Time {
	if !reconnect && next.After(now) && (blocker || next.After(now.Add(interval))) {
		return now
	}
	return next
}

// QueueFailure distinguishes an unanswered launch from a capacity timeout.
func QueueFailure(lang i18n.Lang, limit time.Duration, reason string, interrupted, reconnect bool) string {
	switch {
	case interrupted:
		return i18n.T(lang, "assistant-tasks.start_interrupted")
	case reconnect:
		return i18n.T(lang, "assistant-tasks.start_reconnect_expired")
	default:
		return i18n.T(lang, "assistant-tasks.admission_queue_timeout", i18n.Args{"limit": WaitWords(lang, limit), "reason": reason})
	}
}

// SameQueue compares the persisted representation, including the acquisition
// time, so a completion cannot settle another retry in the same episode.
func SameQueue[T any](current, expected *T) bool {
	if current == nil || expected == nil {
		return false
	}
	a, err := json.Marshal(current)
	b, otherErr := json.Marshal(expected)
	return err == nil && otherErr == nil && bytes.Equal(a, b)
}
