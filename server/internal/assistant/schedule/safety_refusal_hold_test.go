package schedule

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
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

func TestNotDueScheduleNotCountedAndFreshEachRunNotHeld(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	refused := proto.Session{
		SessionID: "conv-source",
		MachineID: "mac",
		Status:    proto.StatusDone,
		TurnError: "The model's safeguards flagged this request.",
		Cwd:       "/repo",
		UpdatedAt: now,
	}
	c, _, _ := newBusyScheduleHarness(t, "later-1", refused)
	c.sched.Tasks = []Task{
		{
			ID:        "later-1",
			Title:     "Future follow up",
			Prompt:    "Later",
			MachineID: "mac",
			SessionID: "conv-source",
			Repeat:    RepeatOnce,
			At:        now.Add(48 * time.Hour),
			Enabled:   true,
		},
		{
			ID:                 "fresh-1",
			Title:              "Fresh recurring",
			Prompt:             "Run fresh",
			Repeat:             RepeatInterval,
			EveryMinutes:       60,
			At:                 now.Add(-time.Minute),
			FreshEachRun:       true,
			ExecutionMachineID: "mac",
			Cwd:                "/repo",
			RunMachineID:       "mac",
			RunSessionID:       "conv-source",
			Enabled:            true,
		},
	}

	c.RunDue(context.Background(), now)
	c.sched.Inflight.Wait()

	if held := c.HeldDueForConversation(context.Background(), "conv-source", now); held != 0 {
		t.Fatalf("not-due follow-up and FreshEachRun task must count as 0 waiting, got %d", held)
	}
	if !c.sched.Tasks[1].At.After(now) {
		t.Fatalf("FreshEachRun recurring task must not be held by its previous refused run; At=%v", c.sched.Tasks[1].At)
	}
}

func TestDailyAndCronRearmOnSafetyRefusalGate(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 5, 0, 0, time.UTC)
	due := now.Add(-2 * time.Minute)
	okRow := proto.Session{SessionID: "conv-source", MachineID: "mac", Assistant: true, Status: proto.StatusDone, Cwd: "/repo", UpdatedAt: now}

	for _, tc := range []struct {
		name string
		task Task
	}{
		{
			name: "daily",
			task: Task{
				ID: "daily-1", Title: "Daily check", Prompt: "DAILY-PROMPT",
				MachineID: "mac", SessionID: "conv-source", Repeat: RepeatDaily,
				Time: due.Format("15:04"), Enabled: true, ArmedAt: now.Add(-time.Hour),
			},
		},
		{
			name: "cron",
			task: Task{
				ID: "cron-1", Title: "Cron check", Prompt: "CRON-PROMPT",
				MachineID: "mac", SessionID: "conv-source", Repeat: RepeatCron,
				Cron: due.Format("04 15 * * *"), Enabled: true, ArmedAt: now.Add(-time.Hour),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h, _ := newBusyScheduleHarness(t, tc.task.ID, okRow)
			c.sched.Tasks = []Task{tc.task}

			// Simulate a safety refusal landing between planning and sending: the central gate returns ErrSafetyRefusalHeld.
			h.sendFn = func(busyCallRecord) error {
				return supervisequeue.ErrSafetyRefusalHeld
			}
			c.RunDue(context.Background(), now)
			c.sched.Inflight.Wait()

			if !c.sched.Tasks[0].LastRun.IsZero() {
				t.Fatalf("task %s LastRun=%v was not restored after ErrSafetyRefusalHeld", tc.task.ID, c.sched.Tasks[0].LastRun)
			}

			// Recovery within catch-up runs the rearmed task (1 rejected gate attempt + 1 delivered recovery run = 2 calls).
			h.sendFn = nil
			c.RunDue(context.Background(), now.Add(time.Minute))
			c.sched.Inflight.Wait()
			if got := countAssistantSends(h); got != 2 {
				t.Fatalf("expected rearmed %s task to run within catch-up (2 total calls: 1 held + 1 sent), got %d", tc.name, got)
			}

			// Recovery past catch-up records RunSkipped in history so it is never lost silently.
			c2, _, _ := newBusyScheduleHarness(t, tc.task.ID, okRow)
			c2.sched.Tasks = []Task{tc.task}
			c2.RunDue(context.Background(), due.Add(dailyCatchUp+5*time.Minute))
			c2.sched.Inflight.Wait()
			_, history, _, _ := c2.PeekSchedule(context.Background())
			foundSkip := false
			for _, run := range history {
				if run.RefID == tc.task.ID && run.Status == RunSkipped {
					foundSkip = true
				}
			}
			if !foundSkip {
				t.Fatalf("expected past-catch-up %s task to be recorded as skipped, history=%+v", tc.name, history)
			}
		})
	}
}
