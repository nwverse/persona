package codexstart

import (
	"context"
	"time"
)

// SendOnceBack sends a new thread its first message, and again while gone says that the connection it goes over is not
// there, for wait at most. Nothing was sent then: any other answer, whatever it says, ends it.
func SendOnceBack(ctx context.Context, wait time.Duration, send func() error, gone func(error) bool) error {
	until := time.NewTimer(wait)
	defer until.Stop()
	again := time.NewTicker(100 * time.Millisecond)
	defer again.Stop()
	for {
		err := send()
		if err == nil || !gone(err) {
			return err
		}
		select {
		case <-again.C:
		case <-until.C:
			return err
		case <-ctx.Done():
			return err
		}
	}
}
