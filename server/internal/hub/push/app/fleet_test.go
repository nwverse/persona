package app_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFleetCoalescer(t *testing.T) {
	var c app.FleetCoalescer
	working := assistantwire.FleetState{Phase: "working", Working: 1, Items: []assistantwire.FleetItem{{ID: "m/a", Kind: "working"}}}
	if now, sched := c.Offer(working); now || !sched {
		t.Fatalf("first change should wait: %v %v", now, sched)
	}
	if now, sched := c.Offer(working); now || sched {
		t.Fatalf("already scheduled: %v %v", now, sched)
	}
	c.SentState(working)
	if now, sched := c.Offer(working); now || sched {
		t.Fatalf("unchanged: %v %v", now, sched)
	}
	asks := working
	asks.Phase, asks.NeedsYou = "needsYou", 1
	asks.Items = append([]assistantwire.FleetItem{{ID: "m/b", Kind: proto.IxPermission, Interaction: "ix1"}}, asks.Items...)
	if now, _ := c.Offer(asks); !now {
		t.Fatal("a new request goes out at once")
	}
	c.SentState(asks)
	less := asks
	less.Working, less.Items = 0, asks.Items[:1]
	if now, sched := c.Offer(less); now || !sched {
		t.Fatalf("no new request: %v %v", now, sched)
	}
}

func TestFleetCoalescerNeedsYouBothWays(t *testing.T) {
	var c app.FleetCoalescer
	working := assistantwire.FleetState{Phase: "working", Working: 1, Items: []assistantwire.FleetItem{{ID: "m/a", Kind: "working"}}}
	asks := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1, Working: 1,
		Items: []assistantwire.FleetItem{{ID: "m/b", Kind: proto.IxQuestion, Interaction: "ix1"}, {ID: "m/a", Kind: "working"}}}
	c.SentState(working)
	if now, _ := c.Offer(asks); !now {
		t.Fatal("a request arriving goes out at once")
	}
	c.SentState(asks)
	if now, _ := c.Offer(working); !now {
		t.Fatal("a request answered goes out at once")
	}
	c.SentState(working)
	more := working
	more.Working = 2
	if now, sched := c.Offer(more); now || !sched {
		t.Fatalf("an ordinary change waits: %v %v", now, sched)
	}
}

func TestFleetCoalescerNewCardWithFieldsOfTheSameAgent(t *testing.T) {
	var c app.FleetCoalescer
	first := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1, Items: []assistantwire.FleetItem{{ID: "m/p", Kind: proto.IxPermission, Since: 1761700000}}}
	c.SentState(first)
	second := first
	second.Items = []assistantwire.FleetItem{{ID: "m/p", Kind: proto.IxPermission, Since: 1761700042}}
	if now, sched := c.Offer(second); !now {
		t.Fatalf("a new card goes out at once: now=%v schedule=%v", now, sched)
	}
}

func TestFleetCoalescerNeedsYouCountPastTheItems(t *testing.T) {
	var c app.FleetCoalescer
	three := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 3, Items: []assistantwire.FleetItem{
		{ID: "m/a", Kind: proto.IxQuestion, Interaction: "ix1"},
		{ID: "m/b", Kind: proto.IxPermission, Interaction: "ix2"},
		{ID: "m/c", Kind: proto.IxPlan, Interaction: "ix3"},
	}}
	c.SentState(three)
	four := three
	four.NeedsYou = 4
	if now, sched := c.Offer(four); !now {
		t.Fatalf("a fourth request goes out at once: now=%v schedule=%v", now, sched)
	}
	c.SentState(four)
	if now, sched := c.Offer(three); !now {
		t.Fatalf("the fourth answered goes out at once: now=%v schedule=%v", now, sched)
	}
	c.SentState(three)
	busier := three
	busier.Working = 2
	if now, sched := c.Offer(busier); now || !sched {
		t.Fatalf("an ordinary change waits: %v %v", now, sched)
	}
}

func TestLiveActivityPayload(t *testing.T) {
	now := time.Unix(1761700000, 0)
	st := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 2, Working: 3}
	start := app.LiveActivityPayload("start", st, now)["aps"].(map[string]any)
	if start["event"] != "start" || start["attributes-type"] != "PersonaActivityAttributes" || start["timestamp"] != now.Unix() {
		t.Fatalf("start %v", start)
	}
	if start["alert"].(map[string]any)["body"] != "2 个需要你 · 3 个在工作" {
		t.Fatalf("alert %v", start["alert"])
	}
	if start["stale-date"] != now.Add(app.FleetStaleIn).Unix() || start["relevance-score"] != 1.0 {
		t.Fatalf("stale / relevance %v", start)
	}
	update := app.LiveActivityPayload("update", st, now)["aps"].(map[string]any)
	if _, ok := update["alert"]; ok {
		t.Fatal("updates do not alert: the interaction push already did")
	}
	if _, ok := update["category"]; ok {
		t.Fatal("no category on activity pushes")
	}
	end := app.LiveActivityPayload("end", st, now)["aps"].(map[string]any)
	if end["dismissal-date"] != now.Unix() {
		t.Fatalf("end %v", end)
	}
}
