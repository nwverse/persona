package schedule

import (
	"context"
	"testing"
	"time"
)

// mismatchStartHost pretends the node answers a session start with an id other than the hub-pre-registered one.
type mismatchStartHost struct {
	*startSequenceHost
	planned []string
	next    int
}

func (h *mismatchStartHost) NewGuestSessionID() string {
	h.next++
	id := "planned-" + string(rune('0'+h.next))
	h.planned = append(h.planned, id)
	return id
}

func TestTrustedRoundIDMismatchIsNotAdopted(t *testing.T) {
	ctx := context.Background()
	_, fh := newFallbackHarness(t, false, ctx)
	h := &mismatchStartHost{startSequenceHost: &startSequenceHost{fallbackHost: fh}}
	h.sendUnknown = func(error) bool { return false }
	c := NewWithFeatures(h, nil, nil, h.PushRoutine, WithTestPorts())
	c.sched.Loaded = true

	task := Task{ID: "deps", Title: "Dependency update", Prompt: "Update dependencies", Repeat: RepeatDaily,
		Time: "09:00", Enabled: true}
	task.OwnerConfigTrust = encodeOwnerConfigTrust(ownerConfigFingerprint(task))
	c.sched.Tasks = []Task{task}
	ex := TaskExecution{MachineID: "box", Launcher: "claude"}
	now := time.Now()

	first, _, adopt, err := c.startScheduledConversation(ctx, task, task, "prompt", ex, true, "claude", false, &scheduledDispatchTracker{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if adopt {
		t.Fatal("a trusted round whose node id differs must not be adopted")
	}
	if first.SessionID != "new-1" {
		t.Fatalf("host returned %q, want new-1", first.SessionID)
	}
	if c.OwnerRunCleanConversation(ctx, ex.MachineID, first.SessionID) {
		t.Fatal("the returned mismatched conversation must not be proven clean")
	}
	if _, ok := c.LiveRound(ex.MachineID, h.planned[0], now); ok {
		t.Fatal("the pre-registered round must be ended after a mismatch")
	}
	stored, ok := taskByID(c, task.ID)
	if !ok || stored.RunSessionID != "" {
		t.Fatalf("the mismatched conversation must not become the run binding: ok=%v %+v", ok, stored)
	}

	// The next occurrence pre-registers a fresh id rather than reusing the mismatched conversation.
	second, _, adoptAgain, err := c.startScheduledConversation(ctx, task, task, "prompt", ex, true, "claude", false, &scheduledDispatchTracker{})
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if adoptAgain {
		t.Fatal("the mismatched round stays unadopted on the next start")
	}
	if h.planned[1] == h.planned[0] {
		t.Fatalf("the next round did not pre-register a fresh id: %v", h.planned)
	}
	stored2, ok := taskByID(c, task.ID)
	if !ok || stored2.RunSessionID != "" {
		t.Fatalf("the foreign conversation stayed bound after the next start: ok=%v %+v", ok, stored2)
	}
	_ = second
}
