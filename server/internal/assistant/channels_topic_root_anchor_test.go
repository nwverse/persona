//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/channelroute/routetest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// The main-window message's conversation is the anchor the topic root points at. The first topic follow-up must
// continue that conversation instead of starting a new one.
func TestChannelTopicFollowupInheritsRootConversation(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)
	channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"private_policy":"per_chat","group_policy":"hybrid"}`)

	// The root message's text is irrelevant to the anchor: the real /agent turn settles through the same delivery
	// commit, which records contribution/reply_to/chat_id.
	root := channel.Message{ID: "root-1", Text: "hello", ChatID: "dm-a", ChatKind: channel.ChatKindDirect, Owner: ptr(true)}
	receive := routetest.Receive(t, s.ChannelReceive, root)
	if err := receive(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	rootSession := boundThread(s, channelroute.DirectKey("dm-a"))
	if rootSession == "" {
		t.Fatal("main-window message did not bind its chat")
	}
	registerAssistantSession(f, rootSession)

	follow := channel.Message{
		ID: "follow-1", Text: "topic question", ChatID: "dm-a", ChatKind: channel.ChatKindDirect,
		TopicID: "root-1", Thread: "dm-a:root-1", Owner: ptr(true),
	}
	if err := routetest.Receive(t, s.ChannelReceive, follow)(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)

	if got := boundThread(s, channelroute.TopicKey("dm-a", "root-1")); got != rootSession {
		t.Fatalf("topic bound to %q, want root conversation %q", got, rootSession)
	}
	if got := lastSendOnceSession(f); got != rootSession {
		t.Fatalf("follow-up sent to %q, want %q", got, rootSession)
	}
	if starts := f.sent(); starts != 1 {
		t.Fatalf("topic follow-up started %d conversations, want 1", starts)
	}
}

// The same inheritance applies to a hybrid group: the flat root message lives on the group conversation.
func TestChannelGroupTopicFollowupInheritsRootConversation(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)
	channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"private_policy":"per_chat","group_policy":"hybrid"}`)

	root := channel.Message{ID: "group-root-1", Text: "group agent", ChatID: "group-a", ChatKind: channel.ChatKindGroup, Owner: ptr(true)}
	if err := routetest.Receive(t, s.ChannelReceive, root)(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	rootSession := boundThread(s, channelroute.GroupKey("group-a"))
	if rootSession == "" {
		t.Fatal("group root message did not bind its group")
	}
	registerAssistantSession(f, rootSession)

	follow := channel.Message{
		ID: "group-follow-1", Text: "topic question", ChatID: "group-a", ChatKind: channel.ChatKindGroup,
		TopicID: "group-root-1", Thread: "group-a:group-root-1", Owner: ptr(true),
	}
	if err := routetest.Receive(t, s.ChannelReceive, follow)(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)

	if got := boundThread(s, channelroute.TopicKey("group-a", "group-root-1")); got != rootSession {
		t.Fatalf("group topic bound to %q, want group conversation %q", got, rootSession)
	}
	if got := lastSendOnceSession(f); got != rootSession {
		t.Fatalf("group topic follow-up sent to %q, want %q", got, rootSession)
	}
}

func seedRootAnchor(t *testing.T, s *Service, machine, session, contribution, chatID, rootID string) {
	t.Helper()
	s.chans.mu.Lock()
	defer s.chans.mu.Unlock()
	s.loadChannelStateLocked(context.Background())
	if !s.chans.stLoaded {
		t.Fatal("channel state did not load")
	}
	s.chans.st.ChannelAnchor = s.chans.st.ChannelAnchor.With(machine, session, assistantwire.ChannelAnchor{
		Contribution: contribution,
		ReplyTo:      rootID,
		ChatID:       assistantwire.ChannelChatID(chatID),
		Sequence:     1,
	})
	if err := s.saveChannelStateLocked(); err != nil {
		t.Fatal(err)
	}
}

func testTopicFollowMessage(chatID, rootID string, kind channel.ChatKind) channel.Message {
	return channel.Message{
		ID: "topic-follow", Text: "continue", ChatID: chatID, ChatKind: kind,
		TopicID: rootID, Thread: chatID + ":" + rootID, Owner: ptr(true),
	}
}

// Without a matching anchor the topic opens its own conversation, as before.
func TestChannelTopicRootAnchorMissingStartsNewConversation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel string
		chatID  string
		rootID  string
	}{
		{name: "root unknown", channel: "examplechat", chatID: "dm-a", rootID: "another-root"},
		{name: "other chat", channel: "examplechat", chatID: "dm-b", rootID: "root-1"},
		{name: "other channel", channel: "otherchat", chatID: "dm-a", rootID: "root-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := threadsChannelService(t, true)
			channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
				`{"private_policy":"per_chat","group_policy":"hybrid"}`)
			if !s.seedThreadBinding("examplechat", channelroute.DirectKey("dm-a"), "server", "root-session") {
				t.Fatal("seed chat binding failed")
			}
			seedRootAnchor(t, s, "server", "root-session", tc.channel, tc.chatID, tc.rootID)

			ref, _, err := s.threadBindingForTest(t.Context(), "examplechat", testTopicFollowMessage("dm-a", "root-1", channel.ChatKindDirect))
			if err != nil {
				t.Fatal(err)
			}
			if b := s.lookupThreadBinding(ref); b != nil {
				t.Fatalf("missing/foreign anchor seeded %q", b.SessionID)
			}
		})
	}
}

// A topic that already has a binding, or was reset with an empty binding, is never overwritten by an anchor.
func TestChannelTopicExistingBindingIsNotOverwrittenByAnchor(t *testing.T) {
	s, _, _ := threadsChannelService(t, true)
	channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"private_policy":"per_chat","group_policy":"hybrid"}`)
	if !s.seedThreadBinding("examplechat", channelroute.DirectKey("dm-a"), "server", "root-session") {
		t.Fatal("seed chat binding failed")
	}
	seedRootAnchor(t, s, "server", "root-session", "examplechat", "dm-a", "root-1")

	// An existing topic binding to another conversation wins.
	topicKey := channelroute.TopicKey("dm-a", "root-1")
	if !s.seedThreadBinding("examplechat", topicKey, "server", "topic-session") {
		t.Fatal("seed topic binding failed")
	}
	ref, _, err := s.threadBindingForTest(t.Context(), "examplechat", testTopicFollowMessage("dm-a", "root-1", channel.ChatKindDirect))
	if err != nil {
		t.Fatal(err)
	}
	if b := s.lookupThreadBinding(ref); b == nil || b.SessionID != "topic-session" {
		t.Fatalf("existing topic binding = %v, want topic-session", b)
	}

	// A reset topic keeps its generation and empty binding.
	s.chans.mu.Lock()
	s.loadChannelsLocked(context.Background())
	p := s.chans.prefsForUpdate("examplechat")
	if p.ThreadTopics == nil {
		t.Fatal("no topics")
	}
	id := p.ThreadTopics.Aliases[topicKey]
	topic := p.ThreadTopics.Entities[id]
	topic.Generation = 2
	topic.Binding = assistantwire.ChannelThreadBinding{At: time.Now().UTC()}
	p.ThreadTopics.Entities[id] = topic
	if err := s.saveChannelsLocked("examplechat", p); err != nil {
		t.Fatal(err)
	}
	s.chans.mu.Unlock()

	resetRef, _, err := s.threadBindingForTest(t.Context(), "examplechat", testTopicFollowMessage("dm-a", "root-1", channel.ChatKindDirect))
	if err != nil {
		t.Fatal(err)
	}
	if b := s.lookupThreadBinding(resetRef); b != nil {
		t.Fatalf("reset topic was seeded from anchor: %+v", b)
	}
	if resetRef.generation != 2 {
		t.Fatalf("reset generation = %d, want 2", resetRef.generation)
	}
}

// An expired chat-level binding no longer backs the anchor; the topic opens fresh, like any stale binding.
func TestChannelTopicAnchorExpiredChatBindingDoesNotSeed(t *testing.T) {
	s, _, _ := threadsChannelService(t, true)
	channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"thread_mode":"per_chat_and_topic","thread_idle_hours":1}`)
	now := time.Unix(1_800_000_000, 0).UTC()
	s.setChannelTestClock(func() time.Time { return now })
	if !s.seedThreadBinding("examplechat", channelroute.DirectKey("dm-a"), "server", "root-session") {
		t.Fatal("seed chat binding failed")
	}
	s.chans.mu.Lock()
	s.loadChannelsLocked(context.Background())
	p := s.chans.prefsForUpdate("examplechat")
	id := p.ThreadTopics.Aliases[channelroute.DirectKey("dm-a")]
	topic := p.ThreadTopics.Entities[id]
	topic.Binding.At = now.Add(-2 * time.Hour)
	p.ThreadTopics.Entities[id] = topic
	if err := s.saveChannelsLocked("examplechat", p); err != nil {
		t.Fatal(err)
	}
	s.chans.mu.Unlock()
	seedRootAnchor(t, s, "server", "root-session", "examplechat", "dm-a", "root-1")

	ref, _, err := s.threadBindingForTest(t.Context(), "examplechat", testTopicFollowMessage("dm-a", "root-1", channel.ChatKindDirect))
	if err != nil {
		t.Fatal(err)
	}
	if b := s.lookupThreadBinding(ref); b != nil {
		t.Fatalf("expired chat binding seeded %+v", b)
	}
}

// Visitor full-session routing must not inherit the owner conversation from an owner anchor.
func TestChannelTopicAnchorSkipsGuestWindowRoute(t *testing.T) {
	s, _, _ := threadsChannelService(t, true)
	channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"private_policy":"per_chat","group_policy":"hybrid"}`)
	if !s.seedThreadBinding("examplechat", channelroute.DirectKey("dm-a"), "server", "root-session") {
		t.Fatal("seed chat binding failed")
	}
	seedRootAnchor(t, s, "server", "root-session", "examplechat", "dm-a", "root-1")

	m := channelroute.GuestThreadMessage("dm-a", "root-1")
	ref, _, err := s.threadBindingForTest(t.Context(), "examplechat", m)
	if err != nil {
		t.Fatal(err)
	}
	if b := s.lookupThreadBinding(ref); b != nil {
		t.Fatalf("guest route inherited owner conversation: %+v", b)
	}
}

// A visitor message (even without the in-process guest window marker) never inherits the owner's conversation.
func TestChannelTopicAnchorSkipsGuestIdentity(t *testing.T) {
	s, _, _ := threadsChannelService(t, true)
	channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"private_policy":"per_chat","group_policy":"hybrid"}`)
	if !s.seedThreadBinding("examplechat", channelroute.DirectKey("dm-a"), "server", "root-session") {
		t.Fatal("seed chat binding failed")
	}
	seedRootAnchor(t, s, "server", "root-session", "examplechat", "dm-a", "root-1")

	m := testTopicFollowMessage("dm-a", "root-1", channel.ChatKindDirect)
	m.Guest = &wire.ChannelGuestIdentity{SenderID: "guest-1"}
	ref, _, err := s.threadBindingForTest(t.Context(), "examplechat", m)
	if err != nil {
		t.Fatal(err)
	}
	if b := s.lookupThreadBinding(ref); b != nil {
		t.Fatalf("visitor route inherited owner conversation: %+v", b)
	}
}

// The group policies other than hybrid keep their existing routing. topic policy splits topics; message/shared join
// the group through the existing group alias, so the anchor adds no separate topic identity.
func TestChannelTopicAnchorDoesNotChangeOtherGroupPolicies(t *testing.T) {
	t.Run("topic policy opens its own topic identity", func(t *testing.T) {
		s, _, _ := threadsChannelService(t, true)
		channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
			`{"private_policy":"target","group_policy":"topic"}`)
		if !s.seedThreadBinding("examplechat", channelroute.GroupKey("group-a"), "server", "group-session") {
			t.Fatal("seed group binding failed")
		}
		seedRootAnchor(t, s, "server", "group-session", "examplechat", "group-a", "group-root-1")

		ref, _, err := s.threadBindingForTest(t.Context(), "examplechat",
			testTopicFollowMessage("group-a", "group-root-1", channel.ChatKindGroup))
		if err != nil {
			t.Fatal(err)
		}
		if b := s.lookupThreadBinding(ref); b != nil {
			t.Fatalf("topic policy inherited group session for a new topic: %+v", b)
		}
	})

	for _, policy := range []string{"message", "shared"} {
		t.Run(policy, func(t *testing.T) {
			s, _, _ := threadsChannelService(t, true)
			channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
				`{"private_policy":"target","group_policy":"`+policy+`"}`)
			if !s.seedThreadBinding("examplechat", channelroute.GroupKey("group-a"), "server", "group-session") {
				t.Fatal("seed group binding failed")
			}
			seedRootAnchor(t, s, "server", "group-session", "examplechat", "group-a", "group-root-1")

			ref, _, err := s.threadBindingForTest(t.Context(), "examplechat",
				testTopicFollowMessage("group-a", "group-root-1", channel.ChatKindGroup))
			if err != nil {
				t.Fatal(err)
			}
			b := s.lookupThreadBinding(ref)
			if b == nil || b.SessionID != "group-session" {
				t.Fatalf("%s policy follow-up binding = %+v, want the existing group session", policy, b)
			}
			s.chans.mu.Lock()
			defer s.chans.mu.Unlock()
			p := s.chans.prefsForUpdate("examplechat")
			if policy == "message" {
				// Message policy aliases the structured topic key onto the group identity; shared policy deliberately
				// never exposes it. Neither may create a separate anchor-seeded entity.
				id := p.ThreadTopics.Aliases[channelroute.TopicKey("group-a", "group-root-1")]
				if id == "" {
					t.Fatal("message policy did not alias the structured topic key")
				}
				if topic := p.ThreadTopics.Entities[id]; topic.StructuredKey != channelroute.TopicKey("group-a", "group-root-1") {
					t.Fatalf("message policy created a separate topic entity: %+v", topic)
				}
			}
		})
	}
}

// A topic follow-up whose root conversation is gone starts a new conversation through the existing route fallback.
func TestChannelTopicFollowupWithGoneRootConversationStartsNew(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)
	channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"private_policy":"per_chat","group_policy":"hybrid"}`)

	// The root message's text is irrelevant to the anchor: the real /agent turn settles through the same delivery
	// commit, which records contribution/reply_to/chat_id.
	root := channel.Message{ID: "root-1", Text: "hello", ChatID: "dm-a", ChatKind: channel.ChatKindDirect, Owner: ptr(true)}
	if err := routetest.Receive(t, s.ChannelReceive, root)(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	rootSession := boundThread(s, channelroute.DirectKey("dm-a"))
	if rootSession == "" {
		t.Fatal("no root session")
	}
	// The node no longer lists the root conversation.
	f.setSessions("server", proto.Session{SessionID: "m1", MachineID: "server", Assistant: true})

	follow := testTopicFollowMessage("dm-a", "root-1", channel.ChatKindDirect)
	if err := routetest.Receive(t, s.ChannelReceive, follow)(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	topicSession := boundThread(s, channelroute.TopicKey("dm-a", "root-1"))
	if topicSession == "" || topicSession == rootSession {
		t.Fatalf("topic binding = %q, want a new conversation (root %q)", topicSession, rootSession)
	}
	if f.sent() != 2 {
		t.Fatalf("starts = %d, want 2 (root and replacement)", f.sent())
	}
}
