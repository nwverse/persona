package proto

import "slices"

// WaitingQueued is the messages in s's own runtime queue that still wait to be sent: neither the relayed ones nor those
// already written whose delivery is unconfirmed (QueuedUnconfirmed). The runtime passes the unconfirmed ones over, and
// one can stay for good (#41339), so they hold nothing else back. It can share s.Queued: do not change it.
func WaitingQueued(s Session) []string {
	own := s.Queued[:max(0, len(s.Queued)-int(s.QueuedRelayed))]
	if s.Hierarchy == nil || !slices.ContainsFunc(s.Hierarchy.QueuedUnconfirmed, func(i int) bool { return i >= 0 && i < len(own) }) {
		return own
	}
	waiting := make([]string, 0, len(own))
	for i, text := range own {
		if !slices.Contains(s.Hierarchy.QueuedUnconfirmed, i) {
			waiting = append(waiting, text)
		}
	}
	return waiting
}
