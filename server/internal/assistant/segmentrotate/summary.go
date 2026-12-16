package segmentrotate

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// WaitSummary makes the one bounded summary call: it never waits out a pause or retries, and it stops waiting
// at timeout even when run does not honour its context.
func WaitSummary(ctx context.Context, timeout time.Duration, run func(context.Context) (assistantwire.ModelCompleteResult, error)) (assistantwire.ModelCompleteResult, error) {
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type answer struct {
		out assistantwire.ModelCompleteResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := run(call)
		done <- answer{out, err}
	}()
	select {
	case a := <-done:
		return a.out, a.err
	case <-call.Done():
		return assistantwire.ModelCompleteResult{}, call.Err()
	}
}
