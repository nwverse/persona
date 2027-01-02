package integration_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

// The whole path (#5320's reproduction): a due one-off whose send fails is pushed and its retry armed; what the owner
// does before the retry is due decides whether it goes. It runs in a synctest bubble: the retry's delay is virtual
// time, and synctest.Wait proves a retry that should not go never went, however fast the test runs.
func TestAOneOffRunAgainOrMovedAfterItFailedIsNotRetried(t *testing.T) {
	cases := []struct {
		name    string
		act     func(t *testing.T, h *assistant.Service, clock time.Time)
		runDue  bool
		retried bool
	}{
		{"untouched", func(*testing.T, *assistant.Service, time.Time) {}, false, true},
		{"run now", func(t *testing.T, h *assistant.Service, _ time.Time) {
			cur, _ := taskByID(h, "fu")
			if _, err := h.ScheduleComponent().RunTask(cur, time.Now(), time.Now(), true, false); err != nil {
				t.Fatal(err)
			}
		}, false, false},
		{"moved later", func(_ *testing.T, h *assistant.Service, clock time.Time) { moveTask(h, "fu", clock.Add(time.Hour)) }, false, false},
		{"moved earlier, still after the retry", func(_ *testing.T, h *assistant.Service, clock time.Time) { moveTask(h, "fu", clock.Add(time.Second)) }, false, false},
		{"re-armed already due", func(_ *testing.T, h *assistant.Service, _ time.Time) {
			moveTask(h, "fu", time.Now().Add(-time.Minute))
		}, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := newSchedFakeHub().withMachine()
			h := newSchedStorelessService(t, n)
			h.ScheduleComponent().SchedState().RunRetry = 300 * time.Millisecond
			n.failAssistant = errors.New("machine is offline") // set before anything runs
			synctest.Test(t, func(t *testing.T) {
				t.Cleanup(func() { <-time.After(schedule.RunWatchTimeout) })  // a run that went: its turn watch ends in the bubble
				clock := time.Now().Add(24 * time.Hour).Truncate(time.Second) // a day ahead: never due for the real scheduler either
				h.ScheduleComponent().SetRetryNow(func() time.Time { return clock })
				setTasks(h, schedule.Task{ID: "fu", Title: "看一眼 CI", Prompt: "看一眼 CI", Repeat: schedule.RepeatOnce, At: time.Now().Add(-time.Minute), Enabled: true})
				h.ScheduleComponent().RunDue(context.Background(), time.Now())
				waitRuns(t, h, 1)
				n.mu.Lock()
				n.failAssistant = nil // the machine is back: a retry that goes is seen
				n.mu.Unlock()
				c.act(t, h, clock)
				<-time.After(2 * h.ScheduleComponent().SchedState().RunRetry) // past the retry's delay, then every goroutine has settled
				synctest.Wait()
				runs := waitRuns(t, h, 1)
				if got := slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool { return r.Retried }); got != c.retried {
					t.Fatalf("retried %v, runs %+v", c.retried, runs)
				}
				if c.runDue {
					h.ScheduleComponent().RunDue(context.Background(), time.Now())
					<-time.After(2 * h.ScheduleComponent().SchedState().RunRetry)
					synctest.Wait()
					if got := n.sent(); got != 1 {
						t.Fatalf("automatic retry and runDue produced %d sends, want 1", got)
					}
				}
			})
		})
	}
}

// moveTask is the owner giving a one-off another time in the app (it is on again).
func moveTask(h *assistant.Service, id string, at time.Time) {
	sc := h.ScheduleComponent().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(id); i >= 0 {
		sc.Tasks[i].At, sc.Tasks[i].Enabled = at.UTC(), true
	}
}
