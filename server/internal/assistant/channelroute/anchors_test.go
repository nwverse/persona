package channelroute

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestSharedChannelRepliesKeepOriginalAnchors(t *testing.T) {
	requests := []assistantwire.ChannelAnchor{
		{Contribution: "chat", ChatID: "group-b", ReplyTo: "second", Sequence: 2},
		{Contribution: "chat", ChatID: "group-a", ReplyTo: "first", Sequence: 1},
		{Contribution: "chat", ChatID: "direct", ReplyTo: "third", Sequence: 3},
		{Contribution: "other", ChatID: "group-c", ReplyTo: "first", Sequence: 4},
	}
	var anchors channel.Anchors
	for _, request := range requests {
		anchors = anchors.With("machine", "shared", request)
	}
	for _, request := range requests {
		t.Run(string(request.ChatID), func(t *testing.T) {
			t.Parallel()
			id := channel.AnchorID(request.Contribution, request.ReplyTo)
			args := fmt.Appendf(nil, `{"anchor":%q,"text":%q,"ref":"final"}`, id, request.ChatID)
			var calls int
			send := func(anchor assistantwire.ChannelAnchor, resolved string, reply channel.SendParams) error {
				calls++
				if anchor != request || resolved != id || reply.ReplyTo != request.ReplyTo || reply.Text != string(request.ChatID) || reply.Ref != replyRef(request, "final") {
					t.Errorf("misrouted reply for %+v: %+v", request, reply)
				}
				return nil
			}
			for range 2 {
				if _, err := SendReply(anchors, "machine", "shared", args, send); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 2 {
				t.Fatalf("got %d sends", calls)
			}
		})
	}
}

func TestChannelReplyRejectsAmbiguousOrUnavailableAnchors(t *testing.T) {
	first := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "group-a", ReplyTo: "first", TopicID: "same", Sequence: 1}
	second := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "group-b", ReplyTo: "second", TopicID: "same", Sequence: 2}
	anchors := channel.Anchors(nil).With("machine", "shared", first).With("machine", "shared", second)
	anchors = anchors.With("other", "shared", second).With("machine", "other", second)
	reject := func(saved channel.Anchors, machine, session, args string) {
		t.Helper()
		_, err := SendReply(saved, machine, session, []byte(args), func(assistantwire.ChannelAnchor, string, channel.SendParams) error {
			t.Fatal("unavailable or ambiguous anchor reached the channel")
			return nil
		})
		if err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	args := fmt.Sprintf(`{"text":"Done","anchor":%q}`, channel.AnchorID("chat", first.ReplyTo))
	reject(anchors, "machine", "shared", `{"text":"Done"}`)
	reject(anchors, "machine", "shared", `{"text":"Done","anchor":"unknown"}`)
	reject(anchors, "other", "shared", args)
	reject(anchors, "machine", "other", args)
	reject(anchors.Without("chat"), "machine", "shared", args)
	if got, ok := anchors.Resolve("machine", "shared", channel.AnchorID("chat", first.ReplyTo)); !ok || got != first {
		t.Fatal("unbinding mutated an in-flight snapshot")
	}
}

func TestChannelReplyPhysicalTopicsAfterUnbind(t *testing.T) {
	root := assistantwire.ChannelAnchor{Contribution: "one", ChatID: "group", ReplyTo: "root", Sequence: 1}
	child := assistantwire.ChannelAnchor{Contribution: "one", ChatID: "group", TopicID: "root", ReplyTo: "child", Sequence: 3}
	other := assistantwire.ChannelAnchor{Contribution: "two", ChatID: "group", TopicID: "root", ReplyTo: "other", Sequence: 2}
	for _, sequence := range []int64{2, 4} {
		other.Sequence = sequence
		saved := channel.Anchors(nil).With("m", "s", root).With("m", "s", child).With("m", "s", other)
		clean := saved.Without("two")
		if latest, ok := clean.Resolve("m", "s", ""); !ok || latest != child {
			t.Fatalf("sole topic after unbind: %+v", clean)
		}
		if _, ok := saved.Resolve("m", "s", ""); ok {
			t.Fatal("unbinding changed the original shared snapshot")
		}
		if _, ok := clean.Resolve("m", "s", channel.AnchorID("two", "other")); ok {
			t.Fatal("unbound request survived")
		}
		different := child
		different.TopicID, different.ReplyTo, different.Sequence = "another", "new", 5
		if _, ok := saved.With("m", "s", different).Without("two").Resolve("m", "s", ""); ok {
			t.Fatal("two remaining topics accepted an implicit reply")
		}
	}
}

func TestChannelReplyLegacyRoutingKeyIsNotATopic(t *testing.T) {
	var saved channel.Anchors
	if err := json.Unmarshal([]byte(`{"m/s":{"contribution":"chat","chat_id":"group","reply_to":"second","thread":"cmd:shared","sequence":2,
		"previous":[{"contribution":"chat","chat_id":"group","reply_to":"first","thread":"cmd:shared","sequence":1}]}}`), &saved); err != nil {
		t.Fatal(err)
	}
	if _, ok := saved.Resolve("m", "s", ""); ok {
		t.Fatal("legacy command key allowed an ambiguous reply")
	}
}

func TestChannelAnchorPrivatePersistenceAndLegacyDefault(t *testing.T) {
	privateAnchor := assistantwire.ChannelAnchor{
		Contribution: "chat",
		ChatID:       "dm-1",
		ReplyTo:      "m1",
		Private:      true,
		Sequence:     1,
	}
	raw, err := json.Marshal(channel.Anchors(nil).With("machine", "session", privateAnchor))
	if err != nil {
		t.Fatal(err)
	}
	var restored channel.Anchors
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	got, ok := restored.Resolve("machine", "session", "")
	if !ok || got != privateAnchor || !got.Private {
		t.Fatalf("restored private anchor = %+v, ok=%v; want %+v", got, ok, privateAnchor)
	}

	var legacy channel.Anchors
	if err := json.Unmarshal([]byte(`{"machine/session":{"contribution":"chat","reply_to":"old","sequence":1}}`), &legacy); err != nil {
		t.Fatal(err)
	}
	legacyAnchor, ok := legacy.Resolve("machine", "session", "")
	if !ok || legacyAnchor.Private {
		t.Fatalf("legacy anchor must default to Private=false (fail-closed): %+v, ok=%v", legacyAnchor, ok)
	}
}

func TestConversationForRootMatchesCurrentAndPreviousAnchors(t *testing.T) {
	anchors := channel.Anchors(nil).With("machine", "session-a", assistantwire.ChannelAnchor{
		Contribution: "chat", ChatID: "dm-1", ReplyTo: "root-1", Sequence: 1,
	}).With("machine", "session-b", assistantwire.ChannelAnchor{
		Contribution: "chat", ChatID: "group-1", ReplyTo: "root-2", Sequence: 2,
	})
	// A newer destination on the same conversation moves root-1 into Previous.
	anchors = anchors.With("machine", "session-a", assistantwire.ChannelAnchor{
		Contribution: "chat", ChatID: "dm-1", ReplyTo: "later", Sequence: 3,
	})

	machine, session, ok := anchors.ConversationForRoot("chat", "dm-1", "root-1")
	if !ok || machine != "machine" || session != "session-a" {
		t.Fatalf("previous anchor resolved to %q/%q %v", machine, session, ok)
	}
	if _, _, ok := anchors.ConversationForRoot("chat", "dm-1", "missing"); ok {
		t.Fatal("unknown root matched")
	}
	if _, _, ok := anchors.ConversationForRoot("chat", "dm-2", "root-1"); ok {
		t.Fatal("another chat matched")
	}
	if _, _, ok := anchors.ConversationForRoot("other", "dm-1", "root-1"); ok {
		t.Fatal("another contribution matched")
	}
	if _, _, ok := anchors.ConversationForRoot("", "dm-1", "root-1"); ok {
		t.Fatal("empty contribution matched")
	}
}
