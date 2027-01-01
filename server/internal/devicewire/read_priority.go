package devicewire

import (
	"context"
	"time"
)

type backfillReadKey struct{}

// WithBackfillRead marks ctx as a low-priority background session history backfill
// (such as search indexing or background durable history sweeps). Only explicitly
// marked session.items calls enter the per-machine backfill gate; unmarked calls
// default to foreground priority so interactive session loading is never starved.
func WithBackfillRead(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, backfillReadKey{}, true)
}

// IsBackfillRead reports whether ctx is explicitly marked as a background
// history backfill read.
func IsBackfillRead(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(backfillReadKey{}).(bool)
	return v
}

// IsBackfillCall reports whether an outbound device call for method should carry
// the explicit backfill priority flag on the wire.
func IsBackfillCall(ctx context.Context, method string) bool {
	return method == "session.items" && IsBackfillRead(ctx)
}

// WithBackfillCall attaches WithBackfillRead to ctx when method is session.items
// and backfill is true.
func WithBackfillCall(ctx context.Context, method string, backfill bool) context.Context {
	if method == "session.items" && backfill && !IsBackfillRead(ctx) {
		return WithBackfillRead(ctx)
	}
	return ctx
}

// WithBackfillTimeout applies WithBackfillCall and, when timeout > 0, bounds the
// resulting context with context.WithTimeout.
func WithBackfillTimeout(ctx context.Context, method string, backfill bool, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx = WithBackfillCall(ctx, method, backfill)
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return ctx, func() {}
}
