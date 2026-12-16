package missingreply

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSteerRecoverNow(t *testing.T) {
	const min = time.Minute
	for _, tc := range []struct {
		name     string
		status   string
		starting bool
		age      time.Duration
		want     bool
	}{
		{"starting waits", "working", true, time.Second, false},
		{"working before cap waits", "working", false, min, false},
		{"idle recovers", "idle", false, time.Second, true},
		{"done recovers", "done", false, time.Second, true},
		{"interrupted recovers", "interrupted", false, time.Second, true},
		{"offline recovers", "offline", false, time.Second, true},
		{"unknown waits within cap", "unknown", false, time.Second, false},
		{"hard cap recovers while working", "working", false, steerMaxVerify + time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := steerRecoverNow(tc.status, tc.starting, tc.age); got != tc.want {
				t.Fatalf("steerRecoverNow()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestSteerWatchSinglePerConversation(t *testing.T) {
	const m, s = "m", "s"
	releaseSteerWatch(m, s)
	defer releaseSteerWatch(m, s)
	if !acquireSteerWatch(m, s) {
		t.Fatal("first acquire wins")
	}
	if acquireSteerWatch(m, s) {
		t.Fatal("duplicate steer_timeout must not arm a second watcher")
	}
	releaseSteerWatch(m, s)
	if !acquireSteerWatch(m, s) {
		t.Fatal("after release a watcher may arm again")
	}
}

func TestSteerWatchConcurrentExactlyOne(t *testing.T) {
	const m, s = "m2", "s2"
	releaseSteerWatch(m, s)
	defer releaseSteerWatch(m, s)
	const n = 32
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if acquireSteerWatch(m, s) {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if won != 1 {
		t.Fatalf("concurrent acquires won=%d want 1", won)
	}
}

// At the hard bound with the turn still working and a queued relay, the watcher
// leaves one stable retryable failure notice instead of waiting forever.
func TestWatchSteerTimeoutHardCapLeavesNotice(t *testing.T) {
	c, h := newFake(t)
	const m, s = "server", "conv1"
	h.queued = 1
	h.SetSessions(m, proto.Session{SessionID: s, MachineID: m, Assistant: true, Status: proto.StatusWorking})

	oldInterval, oldMax := steerVerifyInterval, steerMaxVerify
	steerVerifyInterval = time.Millisecond
	steerMaxVerify = time.Millisecond
	t.Cleanup(func() {
		steerVerifyInterval, steerMaxVerify = oldInterval, oldMax
		releaseSteerWatch(m, s)
	})
	releaseSteerWatch(m, s)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { c.WatchSteerTimeout(ctx, m, s); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not close at the hard bound")
	}
	if len(h.feed) != 1 || !strings.HasPrefix(h.feed[0], "assistant-steer-timeout-") {
		t.Fatalf("feed=%v want one stable steer-timeout notice", h.feed)
	}
}

// An observed interrupted status (the Esc cancelled the owner turn) must reach
// the retryable notice: the ordinary Recover treats a stop as intentional and
// otherwise leaves the UI stuck.
func TestWatchSteerTimeoutInterruptedLeavesNotice(t *testing.T) {
	c, h := newFake(t)
	const m, s = "server", "conv3"
	h.SetSessions(m, proto.Session{SessionID: s, MachineID: m, Assistant: true, Status: proto.StatusInterrupted})
	old := steerVerifyInterval
	steerVerifyInterval = time.Millisecond
	t.Cleanup(func() { steerVerifyInterval = old; releaseSteerWatch(m, s) })
	releaseSteerWatch(m, s)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { c.WatchSteerTimeout(ctx, m, s); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not close for interrupted status")
	}
	if len(h.feed) != 1 {
		t.Fatalf("feed=%v want one retryable notice", h.feed)
	}
}

// A session carrying the node's stopped turn-error is the Esc cancellation too:
// Recover skips Stopped sessions, so the watcher must emit the retry notice.
func TestWatchSteerTimeoutStoppedTurnErrorLeavesNotice(t *testing.T) {
	c, h := newFake(t)
	const m, s = "server", "conv4"
	h.SetSessions(m, proto.Session{SessionID: s, MachineID: m, Assistant: true,
		Status: proto.StatusIdle, TurnErrorKind: proto.TurnErrorStopped})
	old := steerVerifyInterval
	steerVerifyInterval = time.Millisecond
	t.Cleanup(func() { steerVerifyInterval = old; releaseSteerWatch(m, s) })
	releaseSteerWatch(m, s)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { c.WatchSteerTimeout(ctx, m, s); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not close for stopped turn error")
	}
	if len(h.feed) != 1 {
		t.Fatalf("feed=%v want one retryable notice", h.feed)
	}
}

// A persisted owner input newer than the steer supersedes the watcher.
func TestOwnerInputSuperseded(t *testing.T) {
	c, _ := newFake(t)
	const m, s = "server", "conv2"
	future := time.Now().Add(time.Hour)
	c.RememberInput(context.Background(), m, s, "new-owner-msg", future)
	if !c.ownerInputSuperseded(context.Background(), m, s, time.Now()) {
		t.Fatal("a newer owner input must supersede the armed steer")
	}
	if c.ownerInputSuperseded(context.Background(), "other", s, time.Now()) {
		t.Fatal("a different machine must not supersede")
	}
}
