package push

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// These tests pin NotifyPush's session mutes and keyless notify_user cooldown. Every time read uses
// the pusher's injected clock; none waits on the wall clock.

func keylessNotify(machine, session, title, body string) assistantwire.Notification {
	return assistantwire.Notification{
		ID: "ntf_" + randomHex(8), Kind: assistantwire.NotifyPush, Subtitle: "Persona",
		DeviceID: machine, SessionID: session, Title: title, Body: body, Asked: true,
		GateClass: assistantwire.PushGateSubscribed,
	}
}

func notifyDropOf(out *Outcome) string {
	if out == nil {
		return ""
	}
	return out.Dropped
}

// The first keyless P1 is held by grading and reaches no route. Its reservation must be released:
// the first identical explicit P0 rings, and only the repeat after that successful P0 cools down.
func TestKeylessNotifyHeldDoesNotSpendCooldown(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.SetGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	n := keylessNotify("m1", "s1", "Build blocked", "Needs action")
	n.Level = assistantwire.LevelP1
	out, err := h.deliverPushFrom(assistantwire.AssistantID, n)
	if err != nil || heldOf(out) != interceptReasonP1 || out.Devices != 0 {
		t.Fatalf("keyless P1 = %+v, err=%v, want grading hold", out, err)
	}
	if *attempts != 0 {
		t.Fatalf("held P1 made %d APNs attempts, want 0", *attempts)
	}

	p0 := keylessNotify("m1", "s1", "Build blocked", "Needs action")
	p0.Level = assistantwire.LevelP0
	out, err = h.deliverPushFrom(assistantwire.AssistantID, p0)
	if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.Devices != 1 {
		t.Fatalf("first identical P0 after held P1 = %+v, err=%v, want one device route", out, err)
	}
	if *attempts != 1 {
		t.Fatalf("first P0 made %d total APNs attempts, want 1", *attempts)
	}

	repeat := keylessNotify("m1", "s1", "Build blocked", "Needs action")
	repeat.Level = assistantwire.LevelP0
	out, err = h.deliverPushFrom(assistantwire.AssistantID, repeat)
	if err != nil || heldOf(out) != "" || notifyDropOf(out) != interceptReasonNotifyCooldown || out.Devices != 0 {
		t.Fatalf("repeat P0 = %+v, err=%v, want non-held cooldown drop", out, err)
	}
	if answer := pushburst.NotifyAnswer(out); answer.Held || answer.Reason != interceptReasonNotifyCooldown {
		t.Fatalf("cooldown notifyAnswer = %+v, want held=false with cooldown reason", answer)
	}
	if *attempts != 1 {
		t.Fatalf("repeat P0 made %d total APNs attempts, want 1", *attempts)
	}
	f.calls(t, 1)
	if got := len(h.push.heldPushesView("", 0)); got != 1 {
		t.Fatalf("intercepts = %d, want only the grading-held P1", got)
	}
}

// No selected device route and an all-filtered route both release the reservation. Restoring a
// usable device makes the identical first alert deliverable; only its next repeat is suppressed.
func TestKeylessNotifyUndeliveredCanRetry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prepare    func(*desk) string
		restore    func(*desk)
		wantReason string
	}{
		{
			name: "no device",
			prepare: func(h *desk) string {
				h.push.mu.Lock()
				delete(h.push.devices, "phone")
				h.push.mu.Unlock()
				return "no_device"
			},
			restore: func(h *desk) {
				if err := h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"}); err != nil {
					t.Errorf("restore device: %v", err)
				}
			},
		},
		{
			name: "all filtered",
			prepare: func(h *desk) string {
				if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways, MutedManagers: []string{assistantwire.AssistantID}}); err != nil {
					t.Errorf("mute manager: %v", err)
				}
				return "filtered"
			},
			restore: func(h *desk) {
				if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways}); err != nil {
					t.Errorf("unmute manager: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := gradingHub(t)
			attempts := gradingAttempts(h)
			wantReason := tc.prepare(h)
			n := keylessNotify("m1", "s1", "Done", "all green")
			n.Level = assistantwire.LevelP0
			out, err := h.deliverPushFrom(assistantwire.AssistantID, n)
			if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.Devices != 0 || pushburst.NotifyReason(out.Devices, out.Reachable) != wantReason {
				t.Fatalf("undelivered first alert = %+v, reason=%q, err=%v, want %q", out, pushburst.NotifyReason(out.Devices, out.Reachable), err, wantReason)
			}
			if *attempts != 0 && tc.name == "no device" {
				t.Fatalf("no-device alert made %d APNs attempts, want 0", *attempts)
			}

			tc.restore(h)
			retry := keylessNotify("m1", "s1", "Done", "all green")
			retry.Level = assistantwire.LevelP0
			out, err = h.deliverPushFrom(assistantwire.AssistantID, retry)
			if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.Devices == 0 {
				t.Fatalf("retry after restoring delivery = %+v, err=%v, want delivered", out, err)
			}
			repeat := keylessNotify("m1", "s1", "Done", "all green")
			repeat.Level = assistantwire.LevelP0
			out, err = h.deliverPushFrom(assistantwire.AssistantID, repeat)
			if err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown {
				t.Fatalf("repeat after delivered retry = %+v, err=%v, want cooldown", out, err)
			}
			f.calls(t, 1)
		})
	}
}

// Identical delivered keyless wording cools down for ten minutes. Identity and content variations
// remain independent, and the injected clock controls the boundary exactly.
func TestKeylessNotifyCooldownDedup(t *testing.T) {
	h, f := gradingHub(t)
	attempts := gradingAttempts(h)
	first := keylessNotify("m1", "s1", "Done", "all green")
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, first); err != nil || notifyDropOf(out) != "" {
		t.Fatalf("first keyless alert = %+v, err=%v, want delivered", out, err)
	}
	out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "s1", "Done", "all green"))
	if err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown || heldOf(out) != "" {
		t.Fatalf("repeat keyless alert = %+v, err=%v, want cooldown drop", out, err)
	}
	for i, n := range []assistantwire.Notification{
		keylessNotify("m1", "s1", "Done", "all red"),
		keylessNotify("m1", "s1", "Heads up", "all green"),
		keylessNotify("m1", "s2", "Done", "all green"),
		keylessNotify("m2", "s1", "Done", "all green"),
	} {
		if out, err := h.deliverPushFrom(assistantwire.AssistantID, n); err != nil || notifyDropOf(out) != "" {
			t.Fatalf("independent alert %d = %+v, err=%v, want delivered", i, out, err)
		}
	}
	if *attempts != 5 {
		t.Fatalf("%d APNs attempts after independent alerts, want 5", *attempts)
	}

	moveGradingClock(h, h.push.now().Add(9*time.Minute))
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "s1", "Done", "all green")); err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown {
		t.Fatalf("repeat at nine minutes = %+v, err=%v, want cooldown", out, err)
	}
	moveGradingClock(h, h.push.now().Add(time.Minute))
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "s1", "Done", "all green")); err != nil || notifyDropOf(out) != "" {
		t.Fatalf("repeat at ten minutes = %+v, err=%v, want delivered", out, err)
	}
	f.calls(t, 6)
}

// Explicit related keys and non-Asked pushes skip only the new keyless claim. A whitespace-only
// related key is empty after trimming and therefore uses it.
func TestExplicitKeyAndNonAskedBypassKeylessCooldown(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.SetGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	for range 2 {
		n := keylessNotify("m1", "s1", "Done", "all green")
		n.RelatedKey = "pr-42"
		if out, err := h.deliverPushFrom(assistantwire.AssistantID, n); err != nil || notifyDropOf(out) != "" {
			t.Fatalf("explicit-key alert = %+v, err=%v, want prior behavior", out, err)
		}
	}
	for range 2 {
		n := keylessNotify("m1", "s1", "Done", "all green")
		n.Asked = false
		if out, err := h.deliverPushFrom(assistantwire.AssistantID, n); err != nil || notifyDropOf(out) != "" {
			t.Fatalf("non-Asked alert = %+v, err=%v, want prior behavior", out, err)
		}
	}
	if *attempts != 4 {
		t.Fatalf("%d APNs attempts across bypass cases, want 4", *attempts)
	}

	blank := keylessNotify("m1", "s3", "Done", "all green")
	blank.RelatedKey = "   "
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, blank); err != nil || notifyDropOf(out) != "" {
		t.Fatalf("first whitespace-key alert = %+v, err=%v, want delivered", out, err)
	}
	repeat := blank
	repeat.ID = "ntf_" + randomHex(8)
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, repeat); err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown {
		t.Fatalf("whitespace-key repeat = %+v, err=%v, want cooldown", out, err)
	}
	f.calls(t, 5)
}
