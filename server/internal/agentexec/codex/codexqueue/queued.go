package codexqueue

import (
	"context"
	"time"
)

type queuedKey struct{}

// WithQueued lets a send say the message only waits behind the running turn (the session.send
// answer's `queued`). The returned pointer is flipped by MarkQueued on the same context tree.
func WithQueued(ctx context.Context) (context.Context, *bool) {
	q := new(bool)
	return context.WithValue(ctx, queuedKey{}, q), q
}

// MarkQueued records that the send only waited behind the running turn.
func MarkQueued(ctx context.Context) {
	if q, ok := ctx.Value(queuedKey{}).(*bool); ok {
		*q = true
	}
}

// RecentlyStarted reports whether the node started a turn here within grace and the App has
// written the same turn mark since. The node owns the clock and its test-reassigned grace.
func RecentlyStarted(startedAt time.Time, startMark, mark string, grace time.Duration) bool {
	return !startedAt.IsZero() && time.Since(startedAt) < grace && mark == startMark
}
