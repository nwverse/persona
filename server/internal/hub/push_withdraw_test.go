//go:build !hub_shard || hub_push

package hub

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/proto"
)

// A card's push reports where it went, as an assistant push does (#14736): the manager tells from it whether any device
// could take the push of a hand-off card that expired unanswered.
func TestNotifyInputReportsPushOutcome(t *testing.T) {
	ix := proto.Interaction{ID: "ix_handoff_outcome", MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission,
		ToolName: proto.SecretHandoffTool, Summary: "needs approval"}
	n := assistantwire.Notification{Kind: assistantwire.NotifyInput, DeviceID: "m1", SessionID: "s1", Subtitle: "Mac", Interaction: &ix}

	pend := func(h *Hub) {
		c := ix
		c.Manager = assistantwire.AssistantID
		_, _, _ = h.reported.cards.Announce(c)
	}

	h := newTestHub(t)
	pend(h)
	out, err := h.deliverPushFrom(assistantwire.AssistantID, n)
	if err != nil {
		t.Fatalf("deliverPushFrom: %v", err)
	}
	if out == nil || out.Devices != 0 || out.Held != "" || pushburst.NotifyReason(out.Devices, out.Reachable) != "no_device" {
		t.Fatalf("outcome with no devices = %+v, want devices=0 reason=no_device", out)
	}
	if res := pushburst.NotifyAnswer(out); res.Devices == nil || *res.Devices != 0 || res.Reason != "no_device" || res.Held {
		t.Fatalf("answer with no devices = %+v", res)
	}

	h2, _, _ := relayHub(t)
	pend(h2)
	out2, err := h2.deliverPushFrom(assistantwire.AssistantID, n)
	if err != nil {
		t.Fatalf("deliverPushFrom with a device: %v", err)
	}
	if out2 == nil || out2.Devices != 1 || pushburst.NotifyReason(out2.Devices, out2.Reachable) != "" {
		t.Fatalf("outcome with one device = %+v, want devices=1 and no reason", out2)
	}
	if res := pushburst.NotifyAnswer(out2); res.Devices == nil || *res.Devices != 1 || res.Reason != "" || res.Held {
		t.Fatalf("answer with one device = %+v", res)
	}
}
