//go:build !hub_shard || hub_push

package hub

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/proto"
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

func notifyDropOf(out *push.Outcome) string {
	if out == nil {
		return ""
	}
	return out.Dropped
}

// A muted push is a delivery drop, not a grading intercept. Unmuting releases no explicit state:
// the muted attempt never reserved the cooldown, so the identical alert can go out immediately.
func TestNotifyPushHonorsSessionMuteWithoutSpendingCooldown(t *testing.T) {
	h, f := gradingHub(t)
	attempts := gradingAttempts(h)
	h.mutes = &Pins{Sessions: []string{"m1/quiet"}}

	out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "quiet", "Done", "all green"))
	if err != nil {
		t.Fatal(err)
	}
	if notifyDropOf(out) != interceptReasonMuted || heldOf(out) != "" || out.Devices != 0 {
		t.Fatalf("muted NotifyPush = %+v, want dropped %q without held", out, interceptReasonMuted)
	}
	answer := pushburst.NotifyAnswer(out)
	if answer.Held || answer.Reason != interceptReasonMuted || answer.Devices == nil || *answer.Devices != 0 {
		t.Fatalf("muted notifyAnswer = %+v, want held=false, reason=muted, devices=0", answer)
	}
	if *attempts != 0 || len(heldPushes(t, h)) != 0 {
		t.Fatalf("muted push made %d APNs attempts and %d intercepts, want zero", *attempts, len(heldPushes(t, h)))
	}

	h.mutes = &Pins{}
	out, err = h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "quiet", "Done", "all green"))
	if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.Devices == 0 {
		t.Fatalf("first alert after unmute = %+v, err=%v, want delivered", out, err)
	}
	f.calls(t, 1)
}

// A legal session-only reference resolves the real machine before applying the exact same session,
// space and Allowed rules as a complete machine/session reference.
func TestNotifyPushSessionOnlyReferenceHonorsMutes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mutes Pins
		muted bool
	}{
		{name: "session mute", mutes: Pins{Sessions: []string{"m1/s1"}}, muted: true},
		{name: "space mute", mutes: Pins{Spaces: []string{"m1/team"}}, muted: true},
		{name: "allowed inside muted space", mutes: Pins{Spaces: []string{"m1/team"}, Allowed: []string{"m1/s1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := gradingHub(t)
			h.mutes = &tc.mutes
			m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
			m.mu.Lock()
			m.sessions = []proto.Session{{MachineID: "m1", SessionID: "s1", SpaceName: "team"}}
			m.mu.Unlock()
			h.fleet.mu.Lock()
			h.machines = []*Machine{m}
			h.byID = map[string]*Machine{"m1": m}
			h.fleet.mu.Unlock()

			for _, machine := range []string{"m1", ""} {
				out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify(machine, "s1", "Done", machine))
				if err != nil {
					t.Fatalf("machine %q: %v", machine, err)
				}
				if tc.muted {
					if notifyDropOf(out) != interceptReasonMuted || heldOf(out) != "" || out.Devices != 0 {
						t.Fatalf("machine %q: outcome = %+v, want muted drop", machine, out)
					}
					if answer := pushburst.NotifyAnswer(out); answer.Held || answer.Reason != interceptReasonMuted {
						t.Fatalf("machine %q: answer = %+v, want non-held muted reason", machine, answer)
					}
				} else if heldOf(out) != "" || notifyDropOf(out) != "" || out.Devices == 0 {
					t.Fatalf("machine %q: Allowed outcome = %+v, want delivered", machine, out)
				}
			}
			wantAttempts := 2
			if tc.muted {
				wantAttempts = 0
			}
			f.calls(t, wantAttempts)
			if got := len(heldPushes(t, h)); got != 0 {
				t.Fatalf("mute gate recorded %d grading intercepts, want 0", got)
			}
		})
	}
}
