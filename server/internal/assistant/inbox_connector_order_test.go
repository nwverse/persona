//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestConnectorLateOwnerReplyKeepsMention(t *testing.T) {
	b := newHeldInbox()
	defer b.Release()
	now := time.Now().UTC().Truncate(time.Second)
	mention := thing(githubHandoffLast(now, "comment:2"), now)
	mention.Kind, mention.Preview = "mention", "Please review the latest revision"
	earlier := now.Add(-time.Minute)
	reply := thing(githubHandoffLast(earlier, "comment:1"), earlier)
	reply.Kind, reply.Done, reply.Sender = "mention", connector.DoneReplied, "owner"
	item := b.bare().ApplyConnector("github", "GitHub", []connector.InboxThing{mention}, now)[0]
	b.bare().ApplyConnector("github", "GitHub", []connector.InboxThing{reply}, now)
	if !item.Open() {
		t.Errorf("earlier reply filed newer mention: done_by=%s", item.DoneBy)
	}
	b.bare().ApplyConnector("github", "GitHub", []connector.InboxThing{mention}, now)
	if !item.Open() || item.Last != mention.Last || item.Count != 1 || item.Section() != record.TierAction {
		t.Fatalf("after replay: done_by=%s last=%s count=%d section=%s", item.DoneBy, item.Last, item.Count, item.Section())
	}
}

func TestConnectorOlderTierKeepsRequest(t *testing.T) {
	b := newHeldInbox()
	defer b.Release()
	now := time.Now().UTC()
	request := thing("new", now)
	request.Why = "review requested"
	item := b.bare().ApplyConnector("github", "GitHub", []connector.InboxThing{request}, now)[0]
	old := thing("old", now.Add(-time.Minute))
	old.Kind, old.Tier, old.Why = "mention", connector.TierFYI, "old bot mention"
	b.bare().ApplyConnector("github", "GitHub", []connector.InboxThing{old}, now)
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
					b := newHeldInbox()
					defer b.Release()
					request := thing("request", tc.request)
					request.Why = "review requested"
					other := thing("other", tc.other)
					other.Tier, other.Why = connector.TierFYI, "information"
					if kind == "reply" {
						other.Done = connector.DoneReplied
					}
					first, second := request, other
					if order == "request last" {
						first, second = second, first
					}
					for _, move := range []connector.InboxThing{first, second, other, request} {
						b.bare().ApplyConnector("example", "Example", []connector.InboxThing{move}, now)
					}
					if len(b.look().Items()) != 1 {
						t.Fatalf("got %d items", len(b.look().Items()))
					}
					for _, it := range b.look().Items() {
						if !it.Open() || it.Last != request.Last || it.Tier != record.TierAction || it.Reason != request.Why || !it.UpdatedAt.Equal(request.At) {
							t.Fatalf("open=%v last=%s tier=%s reason=%s at=%v", it.Open(), it.Last, it.Tier, it.Reason, it.UpdatedAt)
						}
					}
				})
			}
		}
	}
}

func TestConnectorReplyOrderAfterReload(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	request := thing("request", now)
	id := source.ItemID("github", request.Thread, request.Last)
	collectGitHubInbox(t, h.Service, request)
	s := wakeSlotsStateTestReload(t, h)
	reply := thing("reply", now.Add(time.Second))
	reply.Done = connector.DoneReplied
	reply.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "old", At: now.Add(-time.Minute)}
	collectGitHubInbox(t, s, reply)
	it := wakeSlotsStateTestItem(t, s, id)
	if !it.Open() || it.OwnerResponse != nil {
		t.Fatal("stale reply evidence reached settlement")
	}
	reply.OwnerResponse = nil
	collectGitHubInbox(t, s, reply)
	s = wakeSlotsStateTestReload(t, h)
	collectGitHubInbox(t, s, request, reply)
	it = wakeSlotsStateTestItem(t, s, id)
	if it.Open() || it.DoneBy != connector.DoneReplied || it.Count != 1 {
		t.Fatalf("later reply after reload: open=%v done=%s count=%d", it.Open(), it.DoneBy, it.Count)
	}
}

func TestConnectorLaterReplyFirstInBatch(t *testing.T) {
	b := newHeldInbox()
	defer b.Release()
	now := time.Now()
	reply := thing("reply", now)
	reply.Done = connector.DoneReplied
	request := thing("request", now.Add(-time.Minute))
	b.bare().ApplyConnector("example", "Example", []connector.InboxThing{reply, request}, now)
	it := b.look().Items()[source.ItemID("example", request.Thread, request.Last)]
	if it == nil || it.Open() || it.DoneBy != connector.DoneReplied {
		t.Fatal("later reply did not settle the earlier request")
	}
}
