package kb

import (
	"context"
	"sync"
	"time"
)

// DeferContextCallbacks queues SPI mirrors until the caller releases its disk
// claim and mutation locks. Register the returned flush before their releases.
// Legacy callers retain their existing callback context; disk-scoped callers
// propagate cancellation with a fresh five-second budget for each remote call.
func (s *Store) DeferContextCallbacks(ctx context.Context) func() {
	s.enterContextDefer()
	return sync.OnceFunc(func() { s.leaveContextDefer(ctx) })
}

func contextCallbackContext(callCtx []context.Context) (context.Context, context.CancelFunc) {
	if len(callCtx) == 0 {
		return context.Background(), func() {}
	}
	return context.WithTimeout(callCtx[0], 5*time.Second)
}
