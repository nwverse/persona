package push

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/proto"
)

// A card's push carries the manager's level: with the switch on a P1 escalation is held (recorded, no alert) while a
// P0 one and a card that names no level (P0) alert.
func TestQuietCardPushHonoursTheManagersLevel(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.SetGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	card := func(id string) proto.Interaction {
		return proto.Interaction{ID: id, MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission, Summary: "git push"}
	}
	h.notifyInteractionAt("", card("ix_p1"), "box", false, assistantwire.LevelP1, "")
	if *attempts != 0 {
		t.Fatalf("a P1 escalation alerted %d times", *attempts)
	}
	view := h.push.heldPushesView("", 0)
	if len(view) != 1 || view[0].Reason != interceptReasonP1 || view[0].RelatedKey != "ix:ix_p1" {
		t.Fatalf("intercepts %+v, want the held card", view)
	}
	h.notifyInteractionAt("", card("ix_p0"), "box", false, assistantwire.LevelP0, "")
	h.notifyInteraction("", card("ix_plain"), "box", false)
	h.notifyInteractionAt("", card("ix_bad"), "box", false, "P9", "") // a level this hub does not know: a card interrupts
	if *attempts != 3 {
		t.Fatalf("got %d alerts for P0, plain and unknown-level cards, want 3", *attempts)
	}
}

// With the switch off every card alerts, whatever level the manager named.
func TestQuietOffCardPushIgnoresLevel(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.SetGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	h.notifyInteractionAt("", proto.Interaction{ID: "ix1", MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission, Summary: "ls"},
		"box", false, assistantwire.LevelP1, "")
	if *attempts != 1 {
		t.Fatalf("got %d alerts, want 1", *attempts)
	}
	if view := h.push.heldPushesView("", 0); len(view) != 0 {
		t.Fatalf("held with the switch off: %+v", view)
	}
}

// Reply reminders merge per question, not per agent: with the switch on, one agent's second question within 12 hours
// still rings, while a repeat of the same question does not (an older manager without a key is keyed by the text).
func TestQuietReplyReminderKeyedByQuestion(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.SetGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	h.notifyReplyKeyed("", "m1", "box", "s1", "Agent", "Which branch?", "reply:s1@1")
	h.notifyReplyKeyed("", "m1", "box", "s1", "Agent", "Deploy now?", "reply:s1@2")
	if *attempts != 2 {
		t.Fatalf("got %d alerts for two questions of one agent, want 2", *attempts)
	}
	h.notifyReply("", "m1", "box", "s2", "Agent", "Which branch?")
	h.notifyReply("", "m1", "box", "s2", "Agent", "Deploy now?")
	if *attempts != 4 {
		t.Fatalf("got %d alerts, want 4: an older manager's two questions are two keys", *attempts)
	}
}

// What reaches APNs: the manager's push level picks the card's interruption level, and quiet hours still hush every
// one of them to passive without a sound (the existing downgrade is kept).
func TestCardPushInterruptionOnAPNs(t *testing.T) {
	h, f := testLive(t)
	disablePushGradingForTest(t, h.push)
	day := time.Date(2026, 11, 6, 14, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(day.UnixNano())
	h.push.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneOff,
		Quiet: QuietHours{Enabled: true, Start: "23:00", End: "07:00", TZ: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	send := []struct {
		ix    proto.Interaction
		level string
		want  string
	}{
		{proto.Interaction{ID: "ix_perm", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, Summary: "run rm"}, "", pushburst.InterruptionTimeSensitive},
		{proto.Interaction{ID: "ix_q", MachineID: "m", SessionID: "s", Kind: proto.IxQuestion, Summary: "pick one"}, "", pushburst.InterruptionActive},
		{proto.Interaction{ID: "ix_plan", MachineID: "m", SessionID: "s", Kind: proto.IxPlan, Summary: "plan"}, assistantwire.LevelP0, pushburst.InterruptionActive},
		{proto.Interaction{ID: "ix_esc", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, Summary: "escalated"}, assistantwire.LevelP1, pushburst.InterruptionActive},
		{proto.Interaction{ID: "ix_bg", MachineID: "m", SessionID: "s", Kind: proto.IxQuestion, Summary: "fyi"}, assistantwire.LevelP2, pushburst.InterruptionPassive},
	}
	for i, s := range send {
		h.notifyInteractionAt(assistantwire.AssistantID, s.ix, "box", false, s.level, "")
		a := apsOf(t, f.calls(t, i+1)[i])
		if a["interruption-level"] != s.want || a["sound"] != "default" {
			t.Fatalf("%s by day: %v, want %s", s.ix.ID, a, s.want)
		}
	}
	// Inside the window even a blocking approval arrives passive and silent.
	clock.Store(day.Add(12 * time.Hour).UnixNano())
	h.notifyInteraction(assistantwire.AssistantID, proto.Interaction{ID: "ix_night", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, Summary: "run rm"}, "box", false)
	if a := apsOf(t, f.calls(t, len(send)+1)[len(send)]); a["interruption-level"] != pushburst.InterruptionPassive || a["sound"] != nil {
		t.Fatalf("a permission inside quiet hours: %v", a)
	}
}

// An assistant push the manager marked P2 itself (an informational summary) is passive; one whose level the hub
// derived, or a P0 / P1 one, names no level and stays active as before.
func TestSummaryPushInterruption(t *testing.T) {
	h, f := gradingHub(t)
	disablePushGradingForTest(t, h.push)
	send := []struct {
		level string
		want  any
	}{
		{assistantwire.LevelP2, pushburst.InterruptionPassive},
		{"", nil},
		{assistantwire.LevelP1, nil},
		{assistantwire.LevelP0, nil},
	}
	for i, s := range send {
		if err := h.deliverPush(gradingNotification(s.level, "key-"+s.level, "summary "+s.level)); err != nil {
			t.Fatal(err)
		}
		if a := apsOf(t, f.calls(t, i+1)[i]); a["interruption-level"] != s.want || a["sound"] != "default" {
			t.Fatalf("an assistant push at %q: %v, want %v", s.level, a, s.want)
		}
	}
}
