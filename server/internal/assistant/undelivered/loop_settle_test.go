package undelivered

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// compactionRefusal is the node's busy refusal while its process still carries the compaction flag.
func compactionRefusal() error {
	return &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "compacting",
		Data: json.RawMessage(`{"reason":"compacting"}`)}
}

func seenCompaction(state string) assistantwire.DeviceSessions {
	return assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: state},
	}}}
}

// Run the real Loop with a very long poll tick and a short settle interval: the short retry must be woken by its
// own deadline, not by the 15s/global tick (the reviewer's finding #1).
func TestLoopWakesOnShortSettleDeadline(t *testing.T) {
	oldTick, oldSettle := undeliveredTick, undeliveredCompactionSettleWait
	undeliveredTick = time.Hour
	undeliveredCompactionSettleWait = 100 * time.Millisecond
	t.Cleanup(func() { undeliveredTick, undeliveredCompactionSettleWait = oldTick, oldSettle })

	c, h := newBook(t)
	var mu sync.Mutex
	tries := 0
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		mu.Lock()
		defer mu.Unlock()
		tries++
		if tries == 1 {
			return nil, compactionRefusal()
		}
		return nil, nil
	})

	// The compaction ended before the message was kept; the list state is cached even with an empty queue.
	c.Seen(seenCompaction(proto.CompactionDone))
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "after compact", "client_msg_id": "msg-loop"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationBusy, Reason: assistantwire.BusyReasonCompacting,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Loop(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Loop did not stop after ctx cancellation")
		}
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := tries
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	n := tries
	mu.Unlock()
	if n != 2 {
		t.Fatalf("send tries = %d, want the short-deadline retry to deliver without waiting for the long tick", n)
	}
	if c.HasKept(context.Background(), "conv1", "msg-loop") {
		t.Fatal("message still kept after delivery")
	}
}

// When the list already reports compaction ended before the first keep (the node flag lags the boundary), the first
// keep itself must enter the short settle window instead of the 60s fallback (reviewer's finding #2).
func TestFirstKeepAfterCompactionEndedUsesSettleWindow(t *testing.T) {
	oldSettle := undeliveredCompactionSettleWait
	undeliveredCompactionSettleWait = 5 * time.Second
	t.Cleanup(func() { undeliveredCompactionSettleWait = oldSettle })

	c, _ := newBook(t)
	c.Seen(seenCompaction(proto.CompactionDone))
	kept, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "late keep", "client_msg_id": "msg-late"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationBusy, Reason: assistantwire.BusyReasonCompacting,
	})
	if err != nil {
		t.Fatal(err)
	}
	if kept.NextAt == nil {
		t.Fatal("missing next_at")
	}
	until := time.Until(*kept.NextAt)
	if until < 4*time.Second || until > 6*time.Second {
		t.Fatalf("first keep NextAt in %v, want ~5s settle window, not the 60s fallback", until)
	}
	q, _ := c.Views(context.Background())
	if q["conv1"][0].CompactionEndedAt.IsZero() {
		t.Fatal("CompactionEndedAt not recorded for a late first keep")
	}
}

// Repeated list changes must not reset the 30s settle window: the window starts at the first ended list and is
// bounded; afterwards a compacting refusal falls back to the low-frequency interval.
func TestSettleWindowIsNotResetByLaterLists(t *testing.T) {
	oldSettle, oldWindow, oldFallback := undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback
	undeliveredCompactionSettleWait = 100 * time.Millisecond
	undeliveredCompactionSettleWindow = 300 * time.Millisecond
	undeliveredCompactionFallback = time.Second
	t.Cleanup(func() {
		undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback = oldSettle, oldWindow, oldFallback
	})

	c, h := newBook(t)
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		return nil, compactionRefusal()
	})
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "during compact", "client_msg_id": "msg-window"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	}); err != nil {
		t.Fatal(err)
	}
	c.Seen(seenCompaction(proto.CompactionRunning))
	c.Seen(seenCompaction(proto.CompactionDone))
	q, _ := c.Views(context.Background())
	endedAt := q["conv1"][0].CompactionEndedAt
	if endedAt.IsZero() {
		t.Fatal("CompactionEndedAt not set")
	}
	// A list change with unrelated background state must not move the window start.
	list := seenCompaction(proto.CompactionDone)
	list.Sessions[0].BackgroundWorking = true
	c.Seen(list)
	q, _ = c.Views(context.Background())
	if !q["conv1"][0].CompactionEndedAt.Equal(endedAt) {
		t.Fatalf("CompactionEndedAt reset to %v, want %v", q["conv1"][0].CompactionEndedAt, endedAt)
	}

	// The refusal after the window is older than the bound: NextAt uses the fallback, not the settle interval.
	b := &c.undelivered
	b.mu.Lock()
	b.st["conv1"][0].CompactionEndedAt = endedAt.Add(-time.Hour)
	b.mu.Unlock()
	c.undeliveredSend(context.Background(), "conv1")
	q, _ = c.Views(context.Background())
	until := time.Until(q["conv1"][0].NextAt)
	if until < 900*time.Millisecond || until > 1100*time.Millisecond {
		t.Fatalf("NextAt in %v after the settle window, want ~1s fallback", until)
	}
}

// While the node keeps refusing with compacting past the 30s settle window, the real loop falls back to the
// low-frequency interval instead of polling on the short settle deadline forever; the window starts once.
func TestLoopFallsBackToLowFrequencyAfterSettleWindow(t *testing.T) {
	oldTick, oldSettle, oldWindow, oldFallback := undeliveredTick, undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback
	undeliveredTick = time.Hour
	undeliveredCompactionSettleWait = 50 * time.Millisecond
	undeliveredCompactionSettleWindow = 300 * time.Millisecond
	undeliveredCompactionFallback = 500 * time.Millisecond
	t.Cleanup(func() {
		undeliveredTick, undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback = oldTick, oldSettle, oldWindow, oldFallback
	})

	c, h := newBook(t)
	var mu sync.Mutex
	var attempts []time.Time
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		mu.Lock()
		attempts = append(attempts, time.Now())
		mu.Unlock()
		return nil, compactionRefusal()
	})

	c.Seen(seenCompaction(proto.CompactionRunning))
	c.Seen(seenCompaction(proto.CompactionDone))
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "stuck compact", "client_msg_id": "msg-stuck"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Loop did not stop after ctx cancellation")
		}
	}()

	// Run past the window plus one low-frequency retry, then inspect the spacing of the last attempts.
	time.Sleep(1500 * time.Millisecond)
	mu.Lock()
	got := append([]time.Time(nil), attempts...)
	mu.Unlock()
	if len(got) < 4 {
		t.Fatalf("attempts = %d, want several short settle retries before the window elapses", len(got))
	}
	last := got[len(got)-2:]
	if gap := last[1].Sub(last[0]); gap < 350*time.Millisecond {
		t.Fatalf("late retry gap %v, want the ~500ms fallback after the settle window", gap)
	}
}

// Multiple kept messages go out FIFO exactly once when the node settles; the loop's deadline timer must not duplicate.
func TestLoopDeliversQueuedMessagesInOrderOnce(t *testing.T) {
	oldTick, oldSettle := undeliveredTick, undeliveredCompactionSettleWait
	undeliveredTick = time.Hour
	undeliveredCompactionSettleWait = 100 * time.Millisecond
	t.Cleanup(func() { undeliveredTick, undeliveredCompactionSettleWait = oldTick, oldSettle })

	c, h := newBook(t)
	var mu sync.Mutex
	var sent []string
	tries := map[string]int{}
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		p := params.(map[string]any)
		id, _ := p["client_msg_id"].(string)
		mu.Lock()
		defer mu.Unlock()
		tries[id]++
		if id == "msg-a" && tries[id] == 1 {
			return nil, compactionRefusal()
		}
		sent = append(sent, id)
		return nil, nil
	})

	c.Seen(seenCompaction(proto.CompactionDone))
	for _, id := range []string{"msg-a", "msg-b"} {
		if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
			MachineID: "server", SessionID: "conv1",
			Params: map[string]any{"text": id, "client_msg_id": id},
			Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
		}); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()
	defer cancel()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(sent)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	got := append([]string(nil), sent...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "msg-a" || got[1] != "msg-b" {
		t.Fatalf("delivery order = %v, want [msg-a msg-b] exactly once", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop did not stop")
	}
}
