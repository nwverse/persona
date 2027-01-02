package push

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// When push grading is off (default), only two classes of pushes ring the phone:
//  1. Owner decision cards (categories 1-6, ask_user, needs_user, escalated cards);
//  2. Owner-subscribed alerts/reminders (category 7, scheduled/watch tasks, verified one-time owner_quote).
//
// Routine progress/result notify_user pushes (including a self-declared P0 without a verified source) do not ring
// APNs and land in assistant.notifications with held=true and an explicit held_reason.
func TestDecisionGateOffAllowsThreeClassesAndSuppressesRoutineNotifyUser(t *testing.T) {
	h, f := gradingHub(t)
	mainGradingProfile(h)
	if err := h.push.SetGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)

	// 1. Class 1: Owner decision cards (NotifyDecide + NotifyInput ask_user) ring.
	dec := assistantwire.Notification{
		ID:        "ntf_decide",
		Kind:      assistantwire.NotifyDecide,
		DeviceID:  "mac",
		SessionID: "main-conv",
		Title:     "Approve release",
		Body:      "Choose option A or B",
		Todo: &assistantwire.NotifyTodo{
			ID:        "todo_1",
			AskedAt:   time.Now().UTC(),
			Recommend: "Option A",
		},
	}
	out, err := h.deliverPushFrom(assistantwire.AssistantID, dec)
	if err != nil || heldOf(out) != "" {
		t.Fatalf("NotifyDecide with grading off: out=%+v err=%v, want pushed", out, err)
	}

	ix := proto.Interaction{
		ID:        "ix_ask_user",
		MachineID: "mac",
		SessionID: "main-conv",
		Kind:      proto.IxQuestion,
		ToolName:  "ask_user",
		Summary:   "Which database region?",
	}
	h.takeFleetInteractionsFrom(assistantwire.AssistantID, []proto.Interaction{ix})
	out, err = h.deliverPushFrom(assistantwire.AssistantID, assistantwire.Notification{
		ID:          "ntf_ask_user",
		Kind:        assistantwire.NotifyInput,
		DeviceID:    "mac",
		SessionID:   "main-conv",
		Level:       assistantwire.LevelP1,
		Interaction: &ix,
	})
	if err != nil || heldOf(out) != "" {
		t.Fatalf("ask_user NotifyInput with grading off: out=%+v err=%v, want pushed", out, err)
	}

	// 2. Class 2: Owner-subscribed scheduled task result (NotifyDone) rings.
	done := gradingNotifyUserPush("briefing-conv", "")
	done.ID = "ntf_done"
	done.Kind = assistantwire.NotifyDone
	done.Asked = false
	out, err = h.deliverPushFrom(assistantwire.AssistantID, done)
	if err != nil || heldOf(out) != "" {
		t.Fatalf("NotifyDone with grading off: out=%+v err=%v, want pushed", out, err)
	}

	// 3. A self-declared P0 notify_user without a verified source is held by the decision gate.
	p0 := gradingNotifyUserPush("routine-conv", assistantwire.LevelP0)
	p0.ID = "ntf_p0"
	out, err = h.deliverPushFrom(assistantwire.AssistantID, p0)
	if err != nil || heldOf(out) != assistantwire.PushHeldDecisionGate {
		t.Fatalf("unverified P0 notify_user with grading off: out=%+v err=%v, want decision gate hold", out, err)
	}

	if *attempts != 3 {
		t.Fatalf("allowed push attempts = %d, want 3", *attempts)
	}
	if calls := len(f.calls(t, 3)); calls != 3 {
		t.Fatalf("APNs calls for allowed classes = %d, want 3", calls)
	}

	// 4. Uncategorized notify_user (progress/result report from main or non-main) must NOT ring when grading is off.
	for _, sess := range []string{"main-conv", "routine-conv", "supervisor-conv"} {
		n := gradingNotifyUserPush(sess, "")
		n.ID = "ntf_progress_" + sess
		n.Title = "progress update from " + sess
		n.Body = "still working in " + sess
		out, err = h.deliverPushFrom(assistantwire.AssistantID, n)
		if err != nil {
			t.Fatalf("deliverPushFrom(%s): %v", sess, err)
		}
		if heldOf(out) == "" {
			t.Fatalf("uncategorized notify_user from %s rang phone with push grading off (held=%q, want non-empty reason)", sess, heldOf(out))
		}
		if out.Devices != 0 {
			t.Fatalf("uncategorized notify_user from %s reported devices=%d, want 0", sess, out.Devices)
		}
	}
	if *attempts != 3 {
		t.Fatalf("uncategorized notify_user triggered phone push attempts: got %d, want 3", *attempts)
	}
	if calls := len(f.calls(t, 3)); calls != 3 {
		t.Fatalf("APNs calls after suppressed notify_user = %d, want still 3", calls)
	}
	// Held pushes under push grading off do not pollute push-grading ln_intercepts.
	if view := h.push.heldPushesView("", 0); len(view) != 0 {
		t.Fatalf("ln_intercepts = %+v, want empty when push grading is off", view)
	}
}
