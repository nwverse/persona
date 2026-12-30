package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ObserveUsageLimit records when conversation id entered its current continuous
// TurnErrorUsageLimit hold. When limitUpdatedAt is non-zero and not in the future,
// a changed value means a fresh usage-limit turn after recovery and restarts the wait.
func (c *HoldCallbacks) ObserveUsageLimit(id string, limitUpdatedAt, now time.Time) time.Time {
	c.limitMu.Lock()
	defer c.limitMu.Unlock()
	if c.limitWaits == nil {
		c.limitWaits = map[string]limitWaitEntry{}
	}
	cur, ok := c.limitWaits[id]
	if !limitUpdatedAt.IsZero() && !limitUpdatedAt.After(now) {
		if !ok || !cur.sourceAt.Equal(limitUpdatedAt) {
			cur = limitWaitEntry{sourceAt: limitUpdatedAt, observedAt: limitUpdatedAt}
			c.limitWaits[id] = cur
		}
		return cur.observedAt
	}
	if !ok || !cur.sourceAt.IsZero() {
		cur = limitWaitEntry{observedAt: now}
		c.limitWaits[id] = cur
	}
	return cur.observedAt
}

// ClearUsageLimit resets the tracked usage-limit hold timer for id so a future
// usage limit starts a new wait window from scratch.
func (c *HoldCallbacks) ClearUsageLimit(id string) {
	c.limitMu.Lock()
	defer c.limitMu.Unlock()
	delete(c.limitWaits, id)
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
		c.ClearUsageLimit(id)
		return false
	}
	limitSince := c.ObserveUsageLimit(id, row.UpdatedAt, now)
	return UsageLimitEscalationReady(row, queuedAt, limitSince, now, escalateAfter)
}
