package sessionexec

import (
	"context"
	"time"
)

// InterruptWindow is interruptForSteer's settlement wait.
const InterruptWindow = 3 * time.Second

// SteerTick is the settlement poll interval.
const SteerTick = 50 * time.Millisecond

// WaitInterrupt performs one interrupt attempt then polls settled until the
// window elapses. It returns settled=true when the attempt reported done or
// the predicate first held. An interrupt error while the window is still live
// is returned verbatim for the root to map to its localized refusal; a window
// that ends without settlement returns (false, nil), which the root maps to
// steer_timeout. The poll loop mirrors interruptForSteer exactly (#33624).
func WaitInterrupt(ctx context.Context, interrupt func(context.Context) (bool, error), settled func(context.Context) bool) (bool, error) {
	if interrupt == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, InterruptWindow)
	defer cancel()
	done, err := interrupt(ctx)
	if err != nil && ctx.Err() == nil {
		return false, err
	}
	if done && ctx.Err() == nil {
		return true, nil
	}
	if settled == nil {
		return false, nil
	}
	tick := time.NewTicker(SteerTick)
	defer tick.Stop()
	for ctx.Err() == nil {
		if settled(ctx) {
			return true, nil
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return false, nil
}
