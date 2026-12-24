package schedule

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func countAssistantSends(h *busyScheduleHost) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, rec := range h.calls {
		if rec.method == assistantwire.DeviceAssistantSend {
			n++
		}
	}
	return n
}

func TestScheduledFollowupHeldOnSafetyRefusalAndRunsAfterRecovery(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	refused := proto.Session{
		SessionID: "conv-source",
		MachineID: "mac",
		Assistant: true,
		Status:    proto.StatusDone,
		TurnError: "The model's safeguards flagged this request.",
		Cwd:       "/repo",
		UpdatedAt: now,
	}
	c, h, base := newBusyScheduleHarness(t, "followup-1", refused)
	c.sched.Tasks = []Task{{
		ID:        "followup-1",
		Title:     "Follow up on deployment",
		Prompt:    "Check deployment status",
		MachineID: "mac",
		SessionID: "conv-source",
		Repeat:    RepeatOnce,
		At:        now.Add(-time.Minute),
		Enabled:   true,
	}}

	c.RunDue(context.Background(), now)
	c.sched.Inflight.Wait()

	if gotCalls := countAssistantSends(h); gotCalls != 0 {
		t.Fatalf("expected 0 scheduled sends while target conversation is on a safety refusal, got %d", gotCalls)
	}
	if !c.sched.Tasks[0].Enabled {
		t.Fatal("scheduled follow-up must remain enabled while held on a safety refusal")
	}
	if held := c.HeldDueForConversation(context.Background(), "conv-source", now); held != 1 {
		t.Fatalf("HeldDueForConversation = %d, want 1", held)
	}

	// Clear the refusal (normal turn / rewind / clear / segment replace) and run due tasks again.
	recovered := refused
	recovered.TurnError = ""
	recovered.LastText = "Ready."
	base.SetSessions("mac", recovered)

	c.RunDue(context.Background(), now.Add(time.Minute))
	c.sched.Inflight.Wait()

	if gotCalls := countAssistantSends(h); gotCalls != 1 {
		t.Fatalf("expected scheduled follow-up to deliver once after refusal cleared, got %d sends", gotCalls)
	}
	if c.sched.Tasks[0].Enabled {
		t.Fatal("one-off scheduled follow-up should be consumed after delivery")
	}
}
