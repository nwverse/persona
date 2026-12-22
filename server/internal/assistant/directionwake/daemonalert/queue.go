package daemonalert

import "github.com/nwverse/persona/server/internal/assistantwire"

// EvaluateQueue applies the replacement and capacity rules to alert-only queue entries. Replacement wins even when
// the target already has limit alerts; a genuinely new key is refused once count reaches limit.
func EvaluateQueue(entries []assistantwire.DaemonAlertQueueEntry, source, key string, limit int, replace bool) assistantwire.DaemonAlertQueueDecision {
	if limit <= 0 {
		limit = QueueMost
	}
	d := assistantwire.DaemonAlertQueueDecision{ReplaceIndex: -1, Count: len(entries)}
	if replace {
		for _, e := range entries {
			if e.Source != source || e.Key != key || e.Tried || (e.Head && e.Draining) {
				continue
			}
			d.ReplaceIndex = e.Index
			break
		}
	}
	if d.ReplaceIndex < 0 && d.Count >= limit {
		d.Full = true
	}
	return d
}
