//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func channelThing(thread string, ch *connectorwire.ThingChannel, at time.Time) connector.InboxThing {
	t := thing("a", at)
	t.Thread, t.Channel = thread, ch
	return t
}

// A thing's channel is kept on the item's connector block and listed; one that does not hold is left out and the
// thing still becomes an item; a later move without one clears it.
func TestConnectorThingChannelIsKept(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	apply := func(things ...connector.InboxThing) {
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		h.Service.inbox.bare().ApplyConnector("example", "Example", things, now, false)
	}
	apply(
		channelThing("t1", &connectorwire.ThingChannel{ID: "room-1", Kind: "group", Name: " Release room "}, now.Add(-time.Hour)),
		channelThing("t2", &connectorwire.ThingChannel{ID: "room-2", Kind: "Not A Kind"}, now.Add(-time.Hour)),
		channelThing("t3", nil, now.Add(-time.Hour)),
		channelThing("t4", &connectorwire.ThingChannel{Kind: "group"}, now.Add(-time.Hour)),
	)
	byThread := map[string]*record.InboxItem{}
	for _, it := range openItems(h) {
		byThread[it.Connector.Thread] = it
	}
	if len(byThread) != 4 {
		t.Fatalf("items: %d", len(byThread))
	}
	if ch := byThread["t1"].Connector.Channel; ch == nil || *ch != (connectorwire.ThingChannel{ID: "room-1", Kind: "group", Name: "Release room"}) {
		t.Fatalf("t1 channel %+v", ch)
	}
	if ch := byThread["t2"].Connector.Channel; ch == nil || ch.Kind != connectorwire.ChannelOther {
		t.Fatalf("a kind the hub does not know was not kept as other: %+v", ch)
	}
	if byThread["t3"].Connector.Channel != nil || byThread["t4"].Connector.Channel != nil {
		t.Fatalf("no channel, or one that does not hold, was kept: %+v %+v", byThread["t3"].Connector.Channel, byThread["t4"].Connector.Channel)
	}
	_, list := inboxCall(t, h.routes(), "GET", "/api/v1/inbox?sources=all", "")
	listed := 0
	for _, raw := range list["items"].([]any) {
		block, _ := raw.(map[string]any)["connector"].(map[string]any)
		if ch, ok := block["channel"].(map[string]any); ok {
			listed++
			if block["thread"] == "t1" && (ch["id"] != "room-1" || ch["kind"] != "group" || ch["name"] != "Release room") {
				t.Fatalf("listed channel %v", ch)
			}
		}
	}
	if listed != 2 {
		t.Fatalf("items listed with a channel: %d", listed)
	}
	moved := channelThing("t1", nil, now.Add(-time.Minute))
	moved.Last = "b"
	apply(moved)
	if byThread["t1"].Last != "b" || byThread["t1"].Connector.Channel != nil {
		t.Fatalf("a move without a channel kept the old one: %+v", byThread["t1"].Connector)
	}
}
