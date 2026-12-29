package source

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type orderHost struct {
	ledger.Core
	Host
}

func (orderHost) Lang() i18n.Lang                          { return i18n.En }
func (orderHost) Now() time.Time                           { return time.Now() }
func (orderHost) OwnerActive(string, time.Time, time.Time) {}

func orderDesk() *Desk {
	return NewDesk(ledger.New(orderHost{}, nil, nil, nil, nil, nil, nil), orderHost{})
}

func orderMove(last string, at time.Time) connector.InboxThing {
	return connector.InboxThing{Thread: "review", Last: last, At: at, Kind: "review_requested", Tier: connector.TierAction}
}

func TestConnectorLateOwnerReplyKeepsMention(t *testing.T) {
	b := orderDesk()
	now := time.Now().UTC().Truncate(time.Second)
	mention := orderMove("comment:2", now)
	mention.Kind, mention.Preview = "mention", "Please review the latest revision"
	earlier := now.Add(-time.Minute)
	reply := orderMove("comment:1", earlier)
	reply.Kind, reply.Done, reply.Sender = "mention", connector.DoneReplied, "owner"
	item := b.Things("github", "GitHub", []connector.InboxThing{mention}, nil, now)[0]
	b.Things("github", "GitHub", []connector.InboxThing{reply}, nil, now)
	if !item.Open() {
		t.Errorf("earlier reply filed newer mention: done_by=%s", item.DoneBy)
	}
	b.Things("github", "GitHub", []connector.InboxThing{mention}, nil, now)
	if !item.Open() || item.Last != mention.Last || item.Count != 1 || item.Section() != record.TierAction {
		t.Fatalf("after replay: done_by=%s last=%s count=%d section=%s", item.DoneBy, item.Last, item.Count, item.Section())
	}
}

func TestConnectorOlderTierKeepsRequest(t *testing.T) {
	b := orderDesk()
	now := time.Now().UTC()
	request := orderMove("new", now)
	request.Why = "review requested"
	item := b.Things("github", "GitHub", []connector.InboxThing{request}, nil, now)[0]
	old := orderMove("old", now.Add(-time.Minute))
	old.Kind, old.Tier, old.Why = "mention", connector.TierFYI, "old bot mention"
	b.Things("github", "GitHub", []connector.InboxThing{old}, nil, now)
	if item.Last != request.Last || item.Tier != record.TierAction || item.Reason != request.Why {
		t.Fatalf("late event changed current row: last=%s tier=%s reason=%s", item.Last, item.Tier, item.Reason)
	}
}

func TestConnectorRequestOrder(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name           string
		request, other time.Time
	}{
		{"older", now, now.Add(-time.Minute)},
		{"tied", now, now},
		{"undated event", now, time.Time{}},
		{"undated request", time.Time{}, now},
		{"both undated", time.Time{}, time.Time{}},
	} {
		for _, kind := range []string{"reply", "info"} {
			for _, order := range []string{"request first", "request last"} {
				t.Run(tc.name+"/"+kind+"/"+order, func(t *testing.T) {
					b := orderDesk()
					request := orderMove("request", tc.request)
					request.Why = "review requested"
					other := orderMove("other", tc.other)
					other.Tier, other.Why = connector.TierFYI, "information"
					if kind == "reply" {
						other.Done = connector.DoneReplied
					}
					first, second := request, other
					if order == "request last" {
						first, second = second, first
					}
					b.Things("example", "Example", []connector.InboxThing{first}, nil, now)
					for _, move := range []connector.InboxThing{second, other, request} {
						b.Things("example", "Example", []connector.InboxThing{move}, nil, now)
						items := ledgertest.Look(b.book).Items()
						if len(items) != 1 {
							t.Fatalf("after %s got %d items", move.Last, len(items))
						}
						for _, it := range items {
							if !it.Open() || it.Last != request.Last || it.Tier != record.TierAction || it.Reason != request.Why || !it.UpdatedAt.Equal(request.At) {
								t.Fatalf("after %s: open=%v last=%s tier=%s reason=%s at=%v", move.Last, it.Open(), it.Last, it.Tier, it.Reason, it.UpdatedAt)
							}
						}
					}
				})
			}
		}
	}
}

func TestConnectorReplyOrderAfterReload(t *testing.T) {
	b := orderDesk()
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	request := orderMove("request", now)
	id := ItemID("github", request.Thread, request.Last)
	collect := func(moves ...connector.InboxThing) {
		b.Things("github", "GitHub", moves, nil, now)
	}
	reload := func() *record.InboxItem {
		t.Helper()
		var restored record.InboxItem
		if err := json.Unmarshal(record.StateOf(ledgertest.Look(b.book).Items()[id]), &restored); err != nil {
			t.Fatal(err)
		}
		b = orderDesk()
		ledgertest.Look(b.book).Items()[id] = &restored
		return &restored
	}
	collect(request)
	it := reload()
	reply := orderMove("reply", now.Add(time.Second))
	reply.Done = connector.DoneReplied
	reply.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "old", At: now.Add(-time.Minute)}
	collect(reply)

	if !it.Open() || it.OwnerResponse != nil {
		t.Fatal("stale reply evidence reached settlement")
	}
	reply.OwnerResponse = nil
	collect(reply)
	it = reload()
	collect(request, reply)

	if it.Open() || it.DoneBy != connector.DoneReplied || it.Count != 1 {
		t.Fatalf("later reply after reload: open=%v done=%s count=%d", it.Open(), it.DoneBy, it.Count)
	}
}

func TestConnectorLaterReplyFirstInBatch(t *testing.T) {
	b := orderDesk()
	now := time.Now()
	reply := orderMove("reply", now)
	reply.Done = connector.DoneReplied
	request := orderMove("request", now.Add(-time.Minute))
	b.Things("example", "Example", []connector.InboxThing{reply, request}, nil, now)
	it := ledgertest.Look(b.book).Items()[ItemID("example", request.Thread, request.Last)]
	if it == nil || it.Open() || it.DoneBy != connector.DoneReplied {
		t.Fatal("later reply did not settle the earlier request")
	}
}
