package kb

import (
	"context"
	"sync"
	"time"
)

// DeferContextCallbacks queues SPI mirrors until the caller releases its disk
// claim and mutation locks. Register the returned flush before their releases.
// Each event carries its own caller context; the final flusher never lends its
// context to concurrent writers sharing the queue.
func (s *Store) DeferContextCallbacks() func() {
	s.enterContextDefer()
	return sync.OnceFunc(s.leaveContextDefer)
}

func callbackOrigin(callCtx []context.Context) context.Context {
	if len(callCtx) != 0 {
		return callCtx[0]
	}
	return nil
}

func callbackParent(callCtx []context.Context) context.Context {
	if ctx := callbackOrigin(callCtx); ctx != nil {
		return ctx
	}
	return context.Background()
}

func contextCallbackContext(callCtx []context.Context) (context.Context, context.CancelFunc) {
	if len(callCtx) == 0 || callCtx[0] == nil {
		return context.Background(), func() {}
	}
	return context.WithTimeout(callbackParent(callCtx), 5*time.Second)
}
