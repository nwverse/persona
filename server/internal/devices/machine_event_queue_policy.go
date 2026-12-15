package devices

type eventQueueLane uint8

const (
	eventQueueMetrics eventQueueLane = iota
	eventQueueUsage
	eventQueueMain
	eventQueueLaneCount
)

// eventQueueOverflowVictim applies only to the main FIFO. Session revisions are
// replaceable. len(queued) means the arrival is discarded before admission.
func eventQueueOverflowVictim(queued []queuedMachineEvent, incoming string) int {
	for i, item := range queued {
		if item.event == "sessions.revs" {
			return i
		}
	}
	if incoming == "sessions.revs" {
		return len(queued)
	}
	// Prefer keeping queued state writes. Fall back to the oldest event when
	// the queue is entirely state writes so admission never waits for space.
	for i, item := range queued {
		if item.event != "state.put" {
			return i
		}
	}
	return 0
}
