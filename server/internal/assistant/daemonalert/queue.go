package daemonalert

// QueueEntry is the policy projection of one already-queued daemon alert. Index is its position in the full relay
// queue, so the adapter can replace exactly that element. Head and Draining describe the one entry that may already
// be in flight: a tried entry, or the head while a drain is active, must not be rewritten.
type QueueEntry struct {
	Index    int
	Source   string
	Key      string
	Tried    bool
	Head     bool
	Draining bool
}

// QueueDecision says where to put a new alert. ReplaceIndex >= 0 replaces an untried same-source/same-key entry.
// Count is the number of daemon alerts already waiting for the target.
type QueueDecision struct {
	ReplaceIndex int
	Count        int
	Full         bool
}

// EvaluateQueue applies the replacement and capacity rules to alert-only queue entries. Replacement wins even when
// the target already has limit alerts; a genuinely new key is refused once count reaches limit.
func EvaluateQueue(entries []QueueEntry, source, key string, limit int, replace bool) QueueDecision {
	if limit <= 0 {
		limit = QueueMost
	}
	d := QueueDecision{ReplaceIndex: -1, Count: len(entries)}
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
