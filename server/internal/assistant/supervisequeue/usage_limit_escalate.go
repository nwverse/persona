package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ObserveUsageLimit records when conversation id entered its current continuous
// TurnErrorUsageLimit hold. When a conversation previously recovered (ClearUsageLimit),
// a stale UpdatedAt from before recovery is ignored in favor of now.
func (c *HoldCallbacks) ObserveUsageLimit(id string, limitUpdatedAt, now time.Time) time.Time {
	c.limitMu.Lock()
	defer c.limitMu.Unlock()
	if c.limitWaits == nil {
		c.limitWaits = map[string]limitWaitEntry{}
	}
	cur, ok := c.limitWaits[id]
	if ok && !cur.observedAt.IsZero() {
		if !limitUpdatedAt.IsZero() && !limitUpdatedAt.After(now) && !cur.sourceAt.Equal(limitUpdatedAt) &&
			(cur.recoveredAt.IsZero() || limitUpdatedAt.After(cur.recoveredAt)) {
			cur = limitWaitEntry{sourceAt: limitUpdatedAt, observedAt: limitUpdatedAt, recoveredAt: cur.recoveredAt}
			c.limitWaits[id] = cur
		}
		return cur.observedAt
	}
	freshSource := !limitUpdatedAt.IsZero() && !limitUpdatedAt.After(now) &&
		(cur.recoveredAt.IsZero() || limitUpdatedAt.After(cur.recoveredAt))
	if freshSource {
		cur = limitWaitEntry{sourceAt: limitUpdatedAt, observedAt: limitUpdatedAt, recoveredAt: cur.recoveredAt}
	} else {
		cur = limitWaitEntry{observedAt: now, recoveredAt: cur.recoveredAt}
	}
	c.limitWaits[id] = cur
	return cur.observedAt
}

// ClearUsageLimit marks conversation id as recovered at now so a subsequent usage-limit
// hold ignores any stale UpdatedAt carried over from before recovery.
func (c *HoldCallbacks) ClearUsageLimit(id string, now time.Time) {
	c.limitMu.Lock()
	defer c.limitMu.Unlock()
	if c.limitWaits == nil {
		c.limitWaits = map[string]limitWaitEntry{}
	}
	cur, ok := c.limitWaits[id]
	if !ok {
		return
	}
	if !cur.observedAt.IsZero() || now.After(cur.recoveredAt) {
		c.limitWaits[id] = limitWaitEntry{recoveredAt: now}
	}
}

// UsageLimitHeldRow reports whether row is currently stopped (not Working, not Starting)
// on an active TurnErrorUsageLimit hold according to HoldForSessionAt.
func UsageLimitHeldRow(row *proto.Session, now time.Time) bool {
	return row != nil &&
		!row.Starting &&
		row.Status != proto.StatusWorking &&
		row.TurnErrorKind == proto.TurnErrorUsageLimit &&
		row.TurnError != "" &&
		HoldForSessionAt(row, true, false, now)
}

// UsageLimitWaitStart returns when the queued decision actually began waiting under
// the current usage-limit hold (never earlier than queuedAt or limitSince).
func UsageLimitWaitStart(queuedAt, limitSince time.Time) time.Time {
	if queuedAt.IsZero() {
		return limitSince
	}
	if limitSince.After(queuedAt) {
		return limitSince
	}
	return queuedAt
}

// UsageLimitEscalationReady reports whether a decision queued at queuedAt has waited
// under an active usage-limit hold on row for at least escalateAfter.
func UsageLimitEscalationReady(row *proto.Session, queuedAt, limitSince, now time.Time, escalateAfter time.Duration) bool {
	if !UsageLimitHeldRow(row, now) {
		return false
	}
	waitStart := UsageLimitWaitStart(queuedAt, limitSince)
	return !waitStart.IsZero() && now.Sub(waitStart) >= escalateAfter
}

// CheckUsageLimitEscalation updates the hold tracker for id and reports whether a
// decision queued at queuedAt is eligible to escalate to main at now.
func (c *HoldCallbacks) CheckUsageLimitEscalation(id string, row *proto.Session, queuedAt, now time.Time, escalateAfter time.Duration) bool {
	if !UsageLimitHeldRow(row, now) {
		c.ClearUsageLimit(id, now)
		return false
	}
	limitSince := c.ObserveUsageLimit(id, row.UpdatedAt, now)
	return UsageLimitEscalationReady(row, queuedAt, limitSince, now, escalateAfter)
}
