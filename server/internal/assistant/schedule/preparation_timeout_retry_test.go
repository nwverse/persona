package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startSequenceHost starts a task's new conversation with errs[i] on attempt i, and conversation "new-1" once they
// run out.
type startSequenceHost struct {
	*fallbackHost
	errs []error
}

func (h *startSequenceHost) StartTaskConversation(_ context.Context, _ Task, _ string, ex TaskExecution, _ string) (proto.Session, error) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	attempt := len(h.started)
	h.started = append(h.started, ex.Launcher)
	if attempt < len(h.errs) {
		return proto.Session{}, h.errs[attempt]
	}
	return proto.Session{MachineID: ex.MachineID, SessionID: "new-1", Launcher: ex.Launcher}, nil
}

// nodeStartRefusal is what the node answers a start it refused before starting a process or writing anything, as it
// reaches the scheduler: code, message and data as on the wire.
func nodeStartRefusal(code, message string, data map[string]any) error {
	raw, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: raw}
}

// A task whose run starts a conversation of its own: the node ran out of time preparing the start (a slow login shell
// resolving the Claude profile) before anything was spawned or written. The occurrence is retried with the pre-delivery
// backoff and runs, instead of failing with a bare deadline that reads as a lost answer (#34479).
func TestNewConversationPreparationTimeoutIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c, fh := newFallbackHarness(t, false, runCtx)
		h := &startSequenceHost{fallbackHost: fh, errs: []error{nodeStartRefusal(devicewire.CodeDeadline,
			"Launch preparation did not finish within 15s.",
			map[string]any{"delivered": "none", "retryable": true, "stage": "preparation_timeout"})}}
		h.sendUnknown = rootSendUnknown
		c = NewWithFeatures(h, nil, nil, h.PushRoutine)
		c.sched.Loaded = true
		c.setTransientRandForTest(func(int64) int64 { return 0 })
		c.SetTransientRetryPolicy(3, 0, 5*time.Second, 60*time.Second, time.Minute, 5*time.Minute)
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}

		sess, err := c.RunTask(task, now, now, false, false)
		if err != nil {
			t.Fatalf("the run failed on a start the node refused before sending anything: %v", err)
		}
		if sess.SessionID != "new-1" {
			t.Fatalf("session = %+v, want the retried start's new-1", sess)
		}
		started, _, _, _ := h.snapshot()
		if len(started) != 2 {
			t.Fatalf("starts = %v, want the refused one and one retry", started)
		}
		runs := busyTaskRuns(c, "job")
		if len(runs) != 1 || runs[0].Status != RunOK || runs[0].DeliveryUnknown {
			t.Fatalf("runs = %+v, want one run that went through", runs)
		}
		cancel()
		synctest.Wait()
	})
}

// What does not say nothing was sent, or says it cannot be sent again, still ends the occurrence at once: a bare
// deadline (the answer may have been lost after the node started the conversation), and coded deadlines that leave
// delivery open or are not retryable.
func TestNewConversationDeadlineWithoutProofIsNotRetried(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"bare deadline", &rpc.Error{Message: context.DeadlineExceeded.Error()}},
		{"delivery unknown", nodeStartRefusal(devicewire.CodeDeadline, "timed out", map[string]any{"delivered": "unknown", "retryable": true})},
		{"not retryable", nodeStartRefusal(devicewire.CodeDeadline, "context canceled", map[string]any{"delivered": "none", "retryable": false})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c, fh := newFallbackHarness(t, false, runCtx)
				h := &startSequenceHost{fallbackHost: fh, errs: []error{tc.err}}
				h.sendUnknown = rootSendUnknown
				c = NewWithFeatures(h, nil, nil, h.PushRoutine)
				c.sched.Loaded = true
				c.setTransientRandForTest(func(int64) int64 { return 0 })
				c.SetTransientRetryPolicy(3, 0, 5*time.Second, 60*time.Second, time.Minute, 5*time.Minute)
				now := time.Now().UTC()
				task := fallbackTask(now)
				task.RunSessionID, task.RunLauncher = "", ""
				c.sched.Tasks = []Task{task}

				if _, err := c.RunTask(task, now, now, false, false); err == nil {
					t.Fatal("the run should fail")
				}
				if started, _, _, _ := h.snapshot(); len(started) != 1 {
					t.Fatalf("starts = %v, want one (no retry)", started)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

// rootSendUnknown is the assistant's own reading of a send's error (sendUnknown) for what these tests send: a refusal
// that says delivered:"none" proves nothing was sent; any other error leaves delivery open.
func rootSendUnknown(err error) bool {
	if err == nil || errors.Is(err, rpc.ErrNotSent) {
		return false
	}
	switch callerror.Delivered(err) {
	case "none":
		return false
	case "unknown", "yes":
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		return re.Code == devicewire.CodeDeadline
	}
	return true
}
