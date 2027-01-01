package scheduledrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

type scheduleGrantKey struct{}

// ScheduleGranting marks the owner's Start (ownerStart) as also letting the plan's scheduled task start these kinds by
// itself: the card's option (POST …/start schedule_grant). ScheduleGrants reads the mark in startPlan.
func ScheduleGranting(ctx context.Context) context.Context {
	return context.WithValue(ctx, scheduleGrantKey{}, true)
}

// ScheduleGrants reports whether ctx carries a ScheduleGranting mark.
func ScheduleGrants(ctx context.Context) bool {
	on, _ := ctx.Value(scheduleGrantKey{}).(bool)
	return on
}

// DispatchWaitID identifies one admitted scheduled occurrence.
func DispatchWaitID(taskID string, due, startedAt time.Time) string {
	sum := sha256.Sum256([]byte(taskID + "\x00" + due.UTC().Format(time.RFC3339Nano) + "\x00" + startedAt.UTC().Format(time.RFC3339Nano)))
	return "dispatch_" + hex.EncodeToString(sum[:12])
}

// ReceiptWaitID identifies one durable task-receipt recheck.
func ReceiptWaitID(machine, sid string, at time.Time) string {
	sum := sha256.Sum256([]byte(machine + "\x00" + sid + "\x00" + at.UTC().Format(time.RFC3339Nano)))
	return "receipt_" + hex.EncodeToString(sum[:12])
}
