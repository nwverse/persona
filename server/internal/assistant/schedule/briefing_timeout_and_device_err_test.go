package schedule

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type slowBriefingStub struct {
	mu            sync.Mutex
	prepareCalled bool
	hasDeadline   bool
	budget        time.Duration
	prepareCtxErr error
}

func (b *slowBriefingStub) Prepare(ctx context.Context, _ *Task, _ time.Time, _ func() bool) bool {
	start := time.Now()
	deadline, ok := ctx.Deadline()
	<-ctx.Done()
	b.mu.Lock()
	b.prepareCalled = true
	b.hasDeadline = ok
	b.budget = deadline.Sub(start)
	b.prepareCtxErr = ctx.Err()
	b.mu.Unlock()
	return false
}

func (*slowBriefingStub) InputsQuiet(context.Context, Task, time.Time) bool                 { return false }
func (*slowBriefingStub) Sent(ScheduleRun, Task)                                            {}
func (*slowBriefingStub) Reached(string)                                                    {}
func (*slowBriefingStub) NotStarted(context.Context, Task, ScheduleRun, bool)               {}
func (*slowBriefingStub) Fallback(context.Context, ScheduleRun, Task, assistantwire.Device) {}

type deviceWithErrHost struct {
	*fallbackHost
	dmu            sync.Mutex
	deviceErrs     []error
	deviceOverride *assistantwire.Device
	deviceFound    bool
	lookupCalls    int
	startCtxErr    error
	startedCount   int
}

func (h *deviceWithErrHost) DeviceWithErr(ctx context.Context, id string) (assistantwire.Device, bool, error) {
	h.dmu.Lock()
	idx := h.lookupCalls
	h.lookupCalls++
	var err error
	if idx < len(h.deviceErrs) {
		err = h.deviceErrs[idx]
	}
	override := h.deviceOverride
	found := h.deviceFound
	h.dmu.Unlock()

	if err != nil {
		return assistantwire.Device{}, false, err
	}
	if override != nil {
		return *override, found, nil
	}
	d, ok := h.fallbackHost.Device(ctx, id)
	return d, ok, nil
}

func (h *deviceWithErrHost) StartTaskConversation(ctx context.Context, _ Task, _ string, ex TaskExecution, _ string) (proto.Session, error) {
	h.dmu.Lock()
	h.startedCount++
	h.startCtxErr = ctx.Err()
	h.dmu.Unlock()
	return proto.Session{MachineID: ex.MachineID, SessionID: "brief-1", Launcher: ex.Launcher}, nil
}

func TestPrepareRoutineFactsTimeoutIsolatedFromDispatchContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		_, fh := newFallbackHarness(t, false, runCtx)
		h := &deviceWithErrHost{fallbackHost: fh}
		brief := &slowBriefingStub{}
		c := NewWithFeatures(h, brief, nil, h.PushRoutine)
		c.sched.Loaded = true

		now := time.Now().UTC()
		task := fallbackTask(now)
		task.Facts = true
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}

		sess, err := c.RunTask(task, now, now, false, false)
		if err != nil {
			t.Fatalf("RunTask failed after slow prepareRoutineFacts timed out: %v", err)
		}
		if sess.SessionID != "brief-1" {
			t.Fatalf("session = %+v, want brief-1", sess)
		}

		brief.mu.Lock()
		called, hasDeadline, budget, briefErr := brief.prepareCalled, brief.hasDeadline, brief.budget, brief.prepareCtxErr
		brief.mu.Unlock()
		if !called || !hasDeadline {
			t.Fatalf("briefing.Prepare called=%v hasDeadline=%v, want true and true", called, hasDeadline)
		}
		if budget < routineFactsTimeout-time.Second || budget > routineFactsTimeout+time.Second {
			t.Fatalf("prepareRoutineFacts timeout budget = %v, want ~%v", budget, routineFactsTimeout)
		}
		if briefErr != context.DeadlineExceeded {
			t.Fatalf("briefing.Prepare ctx.Err() = %v, want context.DeadlineExceeded", briefErr)
		}

		h.dmu.Lock()
		startedCount, startCtxErr := h.startedCount, h.startCtxErr
		h.dmu.Unlock()
		if startedCount != 1 || startCtxErr != nil {
			t.Fatalf("StartTaskConversation count=%d ctxErr=%v, want 1 and nil", startedCount, startCtxErr)
		}

		cancel()
		synctest.Wait()
	})
}

func TestTaskExecutionDeviceLookupErrorRetriesAsTransientNotOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		_, fh := newFallbackHarness(t, false, runCtx)
		h := &deviceWithErrHost{
			fallbackHost: fh,
			deviceErrs:   []error{context.DeadlineExceeded},
		}
		c := NewWithFeatures(h, nil, nil, h.PushRoutine)
		c.sched.Loaded = true
		c.setTransientRandForTest(func(int64) int64 { return 0 })
		c.SetTransientRetryPolicy(3, 0, 5*time.Second, 60*time.Second, time.Minute, 5*time.Minute)

		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}

		sess, err := c.RunTask(task, now, now, false, false)
		if err != nil {
			t.Fatalf("RunTask failed instead of retrying transient device lookup error: %v", err)
		}
		if sess.SessionID != "brief-1" {
			t.Fatalf("session = %+v, want brief-1", sess)
		}

		h.dmu.Lock()
		lookups, starts := h.lookupCalls, h.startedCount
		h.dmu.Unlock()
		if lookups != 2 || starts != 1 {
			t.Fatalf("lookups=%d starts=%d, want 2 and 1", lookups, starts)
		}
		runs := busyTaskRuns(c, task.ID)
		if len(runs) != 1 || runs[0].Status != RunOK {
			t.Fatalf("runs = %+v, want one RunOK after retry", runs)
		}

		cancel()
		synctest.Wait()
	})
}

func TestTaskExecutionDeviceLookupErrorClassificationAndGenuineOffline(t *testing.T) {
	for _, tc := range []struct {
		name          string
		lookupErr     error
		device        *assistantwire.Device
		found         bool
		wantOffline   bool
		wantTransient bool
	}{
		{
			name:          "deadline exceeded is transient and not offline",
			lookupErr:     context.DeadlineExceeded,
			wantOffline:   false,
			wantTransient: true,
		},
		{
			name:          "rpc closed is transient and not offline",
			lookupErr:     rpc.ErrClosed,
			wantOffline:   false,
			wantTransient: true,
		},
		{
			name:          "bus offline is transient and not offline",
			lookupErr:     bus.ErrOffline,
			wantOffline:   false,
			wantTransient: true,
		},
		{
			name:          "temporary db error is transient and not offline",
			lookupErr:     errors.New("pq: too many connections"),
			wantOffline:   false,
			wantTransient: true,
		},
		{
			name:          "context canceled is neither offline nor transient",
			lookupErr:     context.Canceled,
			wantOffline:   false,
			wantTransient: false,
		},
		{
			name:          "valid inventory with offline device reports execution_offline",
			device:        &assistantwire.Device{ID: "mac", Name: "Workstation", Online: false},
			found:         true,
			wantOffline:   true,
			wantTransient: false,
		},
		{
			name:          "valid inventory missing target device reports execution_offline",
			device:        &assistantwire.Device{},
			found:         false,
			wantOffline:   true,
			wantTransient: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCtx, cancel := context.WithCancel(context.Background())
			defer cancel()

			_, fh := newFallbackHarness(t, false, runCtx)
			h := &deviceWithErrHost{
				fallbackHost:   fh,
				deviceOverride: tc.device,
				deviceFound:    tc.found,
			}
			if tc.lookupErr != nil {
				h.deviceErrs = []error{tc.lookupErr}
			}
			c := NewWithFeatures(h, nil, nil, h.PushRoutine)
			c.sched.Loaded = true

			now := time.Now().UTC()
			task := fallbackTask(now)
			task.RunSessionID, task.RunLauncher = "", ""
			binding := assistantwire.ModelBinding{Provider: "launcher.claude"}

			_, err := c.taskExecutionOn(runCtx, task, "mac", true, binding)
			if err == nil {
				t.Fatal("taskExecutionOn returned nil error, want failure")
			}

			var msg *i18n.Message
			gotOffline := errors.As(err, &msg) && msg.Key == "assistant-schedule.execution_offline"
			if gotOffline != tc.wantOffline {
				t.Fatalf("execution_offline = %v (err=%v), want %v", gotOffline, err, tc.wantOffline)
			}
			if gotTransient := isTransientPreDeliveryError(err); gotTransient != tc.wantTransient {
				t.Fatalf("isTransientPreDeliveryError(%v) = %v, want %v", err, gotTransient, tc.wantTransient)
			}
		})
	}
}
