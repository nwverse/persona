package permconfirm

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// Again is what a start asks once more, beside its check. The check may go by an answer that the card has kept for a
// while, or it would run out of time on a slow computer each time. Whoever takes such an answer that may not hold any
// more says so (AskAgain), and it is asked for past every kept one. A change refuses the start.
type Again struct {
	start context.Context // the start's own, without the check's questions and its clock
	began time.Time
	logf  func(string, ...any)
	wait  sync.WaitGroup

	mu      sync.Mutex
	asked   map[string]bool
	changed bool
}

type againKey struct{}

// NewAgain is what the start with this context asks again.
func NewAgain(start context.Context, logf func(string, ...any)) *Again {
	return &Again{start: start, began: time.Now(), logf: logf, asked: map[string]bool{}}
}

// In is ctx for the start's check.
func (a *Again) In(ctx context.Context) context.Context {
	return context.WithValue(ctx, againKey{}, a)
}

// AskAgain has ask find out, once for each what, whether a kept answer from since that the check with ctx goes by has
// changed. It does not wait for that. Nothing is asked when the answer came after the start began, in any other check, or
// outside one. ask says what an error means: a computer that did not answer in time has changed nothing.
func AskAgain(ctx context.Context, what string, since time.Time, ask func(start context.Context) (changed bool, err error)) {
	a, _ := ctx.Value(againKey{}).(*Again)
	if a == nil || !since.Before(a.began) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asked[what] {
		return
	}
	a.asked[what] = true
	a.wait.Go(func() {
		var changed bool
		var err error
		defer func() {
			if err != nil {
				a.logf("tasks: asking once more what a start goes by: %v", err)
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			a.changed = a.changed || changed
		}()
		defer rpc.CatchHandlerPanic("asking once more what a start goes by", &err)
		changed, err = ask(a.start)
	})
}

// Changed waits for the answers, once the check is over, and says whether one of them is another than the check went by.
func (a *Again) Changed() bool {
	a.wait.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.changed
}
