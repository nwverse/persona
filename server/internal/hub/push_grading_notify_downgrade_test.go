//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push"
)

// gradingNotifyUserPush is a notify_user-shaped push (assistantwire.NotifyPush, Asked=true) from a session on the hub's own machine.
func gradingNotifyUserPush(session, level string) assistantwire.Notification {
	n := gradingNotification(level, "", "notice from "+session)
	n.DeviceID, n.SessionID = "mac", session
	n.Asked = true
	return n
}

// mainGradingProfile marks main-conv on mac as the assistant's main conversation, the way its snapshot would report it.
func mainGradingProfile(h *Hub) {
	h.assistant.profile = &assistantwire.Profile{MachineID: "mac", Main: "main-conv"}
}

// The whole wire path: a non-main conversation's default notify_user (no level named, exactly what the tool sends)
// comes back held with the intercept reason, and nothing reaches APNs.
func TestPushGradingNotifyBusReplyHeldForNonMainConversation(t *testing.T) {
	h, f := gradingHub(t)
	mainGradingProfile(h)
	if err := h.push.SetGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	n := gradingNotifyUserPush("routine-conv", "") // Level empty: the assistant tool no longer prefills P1
	n.ID = "ntf_bus_held"
	res := gradingNotifyBusCall(t, h, n)
	if res["ok"] != true || res["held"] != true || res["reason"] != interceptReasonP1 {
		t.Fatalf("bus reply = %#v, want ok/held/ln_p1_held", res)
	}
	if *attempts != 0 {
		t.Fatalf("got %d phone pushes, want 0", *attempts)
	}
	if calls := len(f.calls(t, 0)); calls != 0 {
		t.Fatalf("APNs got %d calls, want 0", calls)
	}
	if view := heldPushes(t, h); len(view) != 1 || view[0].Reason != interceptReasonP1 {
		t.Fatalf("intercepts = %+v, want one P1 entry", view)
	}
}

// The whole wire path for the main conversation: an unrequested level-less notify_user is held as P1 by default,
// while a server-verified subscribed / owner_quote notice (GateClass=subscribed) pushes with no held fields.
func TestPushGradingNotifyBusReplyPushedForMainConversation(t *testing.T) {
	h, f := gradingHub(t)
	mainGradingProfile(h)
	if err := h.push.SetGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	unreq := gradingNotifyUserPush("main-conv", "")
	unreq.ID = "ntf_bus_main_unreq"
	resUnreq := gradingNotifyBusCall(t, h, unreq)
	if resUnreq["ok"] != true || resUnreq["held"] != true || resUnreq["reason"] != interceptReasonP1 {
		t.Fatalf("unrequested bus reply = %#v, want ok/held/%s", resUnreq, interceptReasonP1)
	}
	n := gradingNotifyUserPush("main-conv", "")
	n.ID = "ntf_bus_main"
	n.GateClass = assistantwire.PushGateSubscribed
	res := gradingNotifyBusCall(t, h, n)
	if res["ok"] != true {
		t.Fatalf("bus reply = %#v, want ok", res)
	}
	if _, ok := res["held"]; ok {
		t.Fatalf("bus reply = %#v, must not say held for a subscribed main-conversation notice", res)
	}
	if *attempts != 1 {
		t.Fatalf("got %d phone pushes, want 1", *attempts)
	}
	if calls := len(f.calls(t, 1)); calls != 1 {
		t.Fatalf("APNs got %d calls, want 1", calls)
	}
}

// heldOf is the ln-mode reason out says the push was held ("" when it was not, or nothing was reported).
func heldOf(out *push.Outcome) string {
	if out == nil {
		return ""
	}
	return out.Held
}
