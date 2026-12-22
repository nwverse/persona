package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// IdleParkedRuntimeQueue reports whether c has positively reported idle or done while still holding
// non-relayed messages parked in its own runtime queue (for example, a runtime that advertises
// QueueSendNow and has queued inputs waiting to drain). An entry whose delivery is unconfirmed
// (QueuedUnconfirmed) is never sent again, so it never drains: it does not count (#38466).
func IdleParkedRuntimeQueue(c proto.Session) bool {
	return (c.Status == proto.StatusIdle || c.Status == proto.StatusDone) && !c.Starting &&
		parkedRuntimeEntries(c) > 0 &&
		c.Capabilities != nil && c.Capabilities.QueueSendNow != nil && *c.Capabilities.QueueSendNow
}

// parkedRuntimeEntries counts c's own runtime queue entries (Queued before the relayed ones) that
// can still drain: those not listed in QueuedUnconfirmed.
func parkedRuntimeEntries(c proto.Session) int {
	n := len(c.Queued) - int(c.QueuedRelayed)
	if n <= 0 {
		return 0
	}
	if c.Hierarchy == nil {
		return n
	}
	inDoubt := map[int]bool{}
	for _, i := range c.Hierarchy.QueuedUnconfirmed {
		if i >= 0 && i < n {
			inDoubt[i] = true
		}
	}
	return n - len(inDoubt)
}

// SelectForParkedRuntimeQueue chooses whether an already-picked index may proceed against
// an idle target with a parked non-relayed runtime queue. Only Withdrawn or due
// DeliveryQueued items may proceed; otherwise it returns (-1, nextWait).
func SelectForParkedRuntimeQueue(n, picked int, now time.Time, entry func(int) (withdrawn, deliveryQueued bool, lookAfter time.Time)) (int, time.Duration) {
	if picked >= 0 && picked < n {
		withdrawn, deliveryQueued, _ := entry(picked)
		if deliveryQueued || withdrawn {
			return picked, 0
		}
	}
	var altWait time.Duration
	for j := range n {
		withdrawn, deliveryQueued, lookAfter := entry(j)
		if withdrawn {
			return j, 0
		}
		if !deliveryQueued {
			continue
		}
		if w := lookAfter.Sub(now); w > 0 {
			if altWait == 0 || w < altWait {
				altWait = w
			}
			continue
		}
		return j, 0
	}
	return -1, altWait
}

// ParkedDeliveryQueuedRecheckWait returns the bounded recheck gap to hold an expired
// DeliveryQueued item while its target remains idle with a parked non-relayed runtime queue.
func ParkedDeliveryQueuedRecheckWait(lookGap, maxWait time.Duration) time.Duration {
	wait := max(lookGap, time.Minute)
	if maxWait > 0 && maxWait < wait {
		wait = max(lookGap, maxWait)
	}
	return wait
}
