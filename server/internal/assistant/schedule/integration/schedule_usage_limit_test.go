package integration_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A scheduled run whose conversation a subscription's usage limit stopped (docs/assistant/agent-work.md "Usage
// limits"): failed and pushed as ever, retried once the limit reset rather than after runRetryDelay (when it would be
// refused again), not at all when its CLI goes on by itself.

// The retry waits for the reset the conversation's words give, not runRetryDelay.
func TestUsageLimitScheduledRunIsRetriedAfterTheReset(t *testing.T) {
	n := newSchedFakeHub().withMachine()
	h := newSchedStorelessService(t, n)
	h.ScheduleComponent().SchedState().RunRetry = time.Hour // an ordinary failure's retry: not within this test
	var mu sync.Mutex
	var resets []time.Time
	h.ScheduleComponent().SchedState().LimitWait = func(reset, now time.Time) time.Duration {
		mu.Lock()
		resets = append(resets, reset)
		mu.Unlock()
		return 50 * time.Millisecond
	}
	limitRun(t, n, h, nil)
	schedWaitFor(t, "the retry", func() bool { return n.sent() >= 2 && retried(h) })
	endRetryTurn(t, n, "s1")
	want, _ := transcript.UsageLimitReset(schedLimitText, time.Now())
	mu.Lock()
	defer mu.Unlock()
	if len(resets) != 1 || !resets[0].Equal(want) {
		t.Fatalf("waited for %v, want %v", resets, want)
	}
}

// A conversation that goes on by itself once the limit resets is not retried.
func TestUsageLimitScheduledRunThatResumesByItselfIsNotRetried(t *testing.T) {
	n := newSchedFakeHub().withMachine()
	h := newSchedStorelessService(t, n)
	h.ScheduleComponent().SchedState().RunRetry = 50 * time.Millisecond
	h.ScheduleComponent().SchedState().LimitWait = func(time.Time, time.Time) time.Duration { return 50 * time.Millisecond }
	reset := time.Now().Add(time.Hour)
	watcher := limitRun(t, n, h, func(c *proto.Session) {
		c.TurnError, c.TurnErrorKind, c.TurnErrorResetsAt, c.TurnErrorResumes = schedLimitText, proto.TurnErrorUsageLimit, &reset, true
	})
	schedWaitFor(t, "the run's watcher to settle its retry", func() bool { return goroutineGone(watcher) })
	if n.sent() != 1 || retried(h) {
		t.Fatalf("retried: %d sends", n.sent())
	}
}

// The wait for the reset is long: a conversation that went on meanwhile (the user said "go on" after the reset) is not
// retried, so what the run does is not done twice.
func TestUsageLimitScheduledRunThatWentOnIsNotRetried(t *testing.T) {
	n := newSchedFakeHub().withMachine()
	h := newSchedStorelessService(t, n)
	h.ScheduleComponent().SchedState().RunRetry = time.Hour
	h.ScheduleComponent().SchedState().LimitWait = func(time.Time, time.Time) time.Duration {
		n.mu.Lock()
		for i := range n.sessions["server"] {
			n.sessions["server"][i].UpdatedAt = time.Now().Add(time.Minute) // a later turn ended meanwhile
			n.sessions["server"][i].LastText = "发好了"
		}
		n.mu.Unlock()
		return 50 * time.Millisecond
	}
	watcher := limitRun(t, n, h, func(c *proto.Session) { c.UpdatedAt = time.Time{} })
	schedWaitFor(t, "the run's watcher to settle its retry", func() bool { return goroutineGone(watcher) })
	if n.sent() != 1 || retried(h) {
		t.Fatalf("retried: %d sends", n.sent())
	}
}

// The error text remains usable when the session record is temporarily unavailable. A later manual turn must still
// cancel the retry even though runLimit had no UpdatedAt to carry through the wait.
func TestUsageLimitScheduledRunThatWentOnAfterMissingSessionIsNotRetried(t *testing.T) {
	n := newSchedFakeHub().withMachine()
	h := newSchedStorelessService(t, n)
	h.ScheduleComponent().SchedState().RunRetry = time.Hour
	hide := false // guarded by n.mu: node answers run under that lock
	n.answerNode(assistant.DeviceSessionItems, func(machine string, params json.RawMessage) (any, error) {
		var p struct {
			Limit int `json:"limit"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Limit == 8 { // watchScheduledRun's final lastTurnAPIError read; the record then disappears temporarily
			hide = true
		}
		return map[string]any{"items": n.items}, nil
	})
	n.answerNode(assistant.DeviceSessionGet, func(machine string, params json.RawMessage) (any, error) {
		if hide {
			return map[string]any{"ok": false}, nil
		}
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &p)
		for _, c := range n.sessions[machine] {
			if c.SessionID == p.SessionID {
				return map[string]any{"session": c, "ok": true}, nil
			}
		}
		return map[string]any{"ok": false}, nil
	})
	h.ScheduleComponent().SchedState().LimitWait = func(time.Time, time.Time) time.Duration {
		n.mu.Lock()
		hide = false
		for i := range n.sessions["server"] {
			n.sessions["server"][i].UpdatedAt = time.Now().Add(time.Minute) // the user's successful turn ended meanwhile
			n.sessions["server"][i].LastText = "发好了"
		}
		n.mu.Unlock()
		return 50 * time.Millisecond
	}
	watcher := limitRun(t, n, h, func(c *proto.Session) { c.UpdatedAt = time.Now().Add(-time.Minute) })
	schedWaitFor(t, "the run's watcher to settle its retry", func() bool { return goroutineGone(watcher) })
	if n.sent() != 1 || retried(h) {
		t.Fatalf("retried: %d sends", n.sent())
	}
}
