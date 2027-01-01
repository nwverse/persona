package hooks

import (
	"context"
	"time"
)

// WatchAgent cancels the returned context once gone reports the watched process missing twice in a row.
func WatchAgent(ctx context.Context, pid int, start string, interval time.Duration, gone func(int, string) bool) (context.Context, func()) {
	if pid <= 0 || gone(pid, start) {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		t := time.NewTicker(interval)
		defer t.Stop()
		misses := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if !gone(pid, start) {
				misses = 0
				continue
			}
			if misses++; misses >= 2 {
				cancel()
				return
			}
		}
	}()
	return ctx, func() { cancel(); <-exited }
}
