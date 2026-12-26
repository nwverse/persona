package permconfirm

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// What a start's check took from before the start is asked once more, one time for each question and beside the check.
// Only a change refuses the start.
func TestAskAgain(t *testing.T) {
	late := func(changed bool, err error) func(context.Context) (bool, error) {
		return func(context.Context) (bool, error) { <-time.After(time.Second); return changed, err }
	}
	for name, tc := range map[string]struct {
		age     time.Duration // of the kept answer, when the start begins
		ask     func(context.Context) (bool, error)
		asked   int64
		changed bool
	}{
		"changed":                  {time.Minute, late(true, nil), 1, true},
		"the same":                 {time.Minute, late(false, nil), 1, false},
		"no answer":                {time.Minute, late(false, errors.New("timeout")), 1, false},
		"a panic":                  {time.Minute, func(context.Context) (bool, error) { panic("x") }, 1, false},
		"it came after the start":  {-time.Millisecond, late(true, nil), 0, false},
		"it came at the same time": {0, late(true, nil), 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var asked atomic.Int64
				began := time.Now()
				again := NewAgain(t.Context(), t.Logf)
				check := again.In(t.Context())
				var tasks sync.WaitGroup
				for range 3 {
					tasks.Go(func() {
						AskAgain(check, "box /code", began.Add(-tc.age), func(ctx context.Context) (bool, error) { asked.Add(1); return tc.ask(ctx) })
					})
				}
				if tasks.Wait(); time.Since(began) != 0 {
					t.Error("the check waited for it")
				}
				if again.Changed() != tc.changed || asked.Load() != tc.asked {
					t.Errorf("changed %t, asked %d times; want %t, %d", again.Changed(), asked.Load(), tc.changed, tc.asked)
				}
			})
		})
	}
	AskAgain(t.Context(), "box /code", time.Time{}, func(context.Context) (bool, error) { t.Error("asked outside a start"); return true, nil })
}
