package channelroute_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	guestChat = "oc_guest"
	guestRoot = "om_root"
	guestDKey = "v2:direct:" + guestChat
	guestTKey = guestChat + ":" + guestRoot
)

func guestKeys(t *testing.T) channelroute.Keys {
	t.Helper()
	return legacyRouting().Keys(channelroute.GuestThreadMessage(guestChat, guestRoot))
}

func guestTopicsWith(binding *assistantwire.ChannelThreadBinding, aliases map[string]assistantwire.ChannelTopicID) *assistantwire.ChannelTopics {
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{},
		Aliases:  map[string]assistantwire.ChannelTopicID{},
	}
	if binding != nil {
		topics.Entities["topic_x"] = assistantwire.ChannelTopic{Generation: 1, Binding: *binding}
	}
	for key, id := range aliases {
		topics.Aliases[key] = id
	}
	return topics
}

func activeGuestBinding(session string, now time.Time) *assistantwire.ChannelThreadBinding {
	return &assistantwire.ChannelThreadBinding{MachineID: wireids.MachineID("mac"), SessionID: wireids.SessionID(session), At: now}
}

func TestGuestOccupantsAreReadOnly(t *testing.T) {
	now := time.Now().UTC()
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"topic_a": {Generation: 3, Binding: *activeGuestBinding("sess_other", now)},
			"topic_b": {Generation: 2},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{
			guestDKey: "topic_a",
			guestTKey: "topic_b",
		},
	}
	keys := guestKeys(t)

	owners := channelroute.GuestOccupants(topics, keys, now, channelroute.ThreadsKeepFor)
	if len(owners) != 2 {
		t.Fatalf("owners = %+v, want primary and alias", owners)
	}
	byKey := map[string]channelroute.GuestOccupant{}
	for _, o := range owners {
		byKey[o.Key()] = o
	}
	if !byKey[guestDKey].Known() || byKey[guestDKey].TopicID() != "topic_a" ||
		!byKey[guestDKey].Active() || byKey[guestDKey].SessionID() != "sess_other" || byKey[guestDKey].Generation() != 3 {
		t.Fatalf("primary owner = %+v", byKey[guestDKey])
	}
	if !byKey[guestTKey].Known() || byKey[guestTKey].Active() {
		t.Fatalf("alias owner should be a known unbound entity, got %+v", byKey[guestTKey])
	}

	// The read must not create aliases or entities.
	if len(topics.Aliases) != 2 || len(topics.Entities) != 2 {
		t.Fatalf("GuestOccupants mutated topics: %+v", topics)
	}
}

func TestGuestAdmissionRefusesTwoForeignLiveOwners(t *testing.T) {
	now := time.Now().UTC()
	topics := guestTopicsWith(nil, map[string]assistantwire.ChannelTopicID{})
	topics.Entities["topic_a"] = assistantwire.ChannelTopic{Generation: 1, Binding: *activeGuestBinding("sess_a", now)}
	topics.Entities["topic_b"] = assistantwire.ChannelTopic{Generation: 1, Binding: *activeGuestBinding("sess_b", now)}
	topics.Aliases[guestDKey] = "topic_a"
	topics.Aliases[guestTKey] = "topic_b"

	owners := channelroute.GuestOccupants(topics, guestKeys(t), now, channelroute.ThreadsKeepFor)
	if channelroute.GuestAdmit(owners, "sess_self") {
		t.Fatalf("two distinct live owners must refuse, got %+v", owners)
	}
	if len(owners) != 2 {
		t.Fatalf("occupants = %+v", owners)
	}
	// Refusal writes nothing: aliases and entities are untouched.
	if topics.Aliases[guestDKey] != "topic_a" || topics.Aliases[guestTKey] != "topic_b" || len(topics.Entities) != 2 {
		t.Fatalf("refusal mutated routes: %+v", topics)
	}
}

func TestGuestAdmissionAllowsSameSessionAndStale(t *testing.T) {
	now := time.Now().UTC()
	ttl := channelroute.ThreadsKeepFor

	t.Run("same session on both keys", func(t *testing.T) {
		topics := guestTopicsWith(activeGuestBinding("sess_self", now), map[string]assistantwire.ChannelTopicID{
			guestDKey: "topic_x", guestTKey: "topic_x",
		})
		owners := channelroute.GuestOccupants(topics, guestKeys(t), now, ttl)
		if !channelroute.GuestAdmit(owners, "sess_self") {
			t.Fatalf("same-session repeat should be allowed: %+v", owners)
		}
	})

	t.Run("one stale key with a live self owner", func(t *testing.T) {
		topics := guestTopicsWith(nil, map[string]assistantwire.ChannelTopicID{})
		topics.Entities["topic_self"] = assistantwire.ChannelTopic{Generation: 1, Binding: *activeGuestBinding("sess_self", now)}
		topics.Entities["topic_stale"] = assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{At: now.Add(-ttl - time.Hour)}}
		topics.Aliases[guestDKey] = "topic_self"
		topics.Aliases[guestTKey] = "topic_stale"
		owners := channelroute.GuestOccupants(topics, guestKeys(t), now, ttl)
		if !channelroute.GuestAdmit(owners, "sess_self") {
			t.Fatalf("a stale second owner should be takeover-able: %+v", owners)
		}
	})

	t.Run("expired foreign owner is takeover-able", func(t *testing.T) {
		topics := guestTopicsWith(nil, map[string]assistantwire.ChannelTopicID{})
		topics.Entities["topic_old"] = assistantwire.ChannelTopic{
			Generation: 1,
			Binding:    assistantwire.ChannelThreadBinding{MachineID: "mac", SessionID: "sess_old", At: now.Add(-ttl - time.Hour)},
		}
		topics.Aliases[guestDKey] = "topic_old"
		owners := channelroute.GuestOccupants(topics, guestKeys(t), now, ttl)
		if !channelroute.GuestAdmit(owners, "sess_new") {
			t.Fatalf("expired owner should be takeover-able: %+v", owners)
		}
	})
}

func TestGuestCommitRejectsOwnershipChangedSinceSnapshot(t *testing.T) {
	now := time.Now().UTC()
	ttl := channelroute.ThreadsKeepFor
	topics := guestTopicsWith(nil, map[string]assistantwire.ChannelTopicID{guestDKey: "topic_a"})
	topics.Entities["topic_a"] = assistantwire.ChannelTopic{Generation: 1, Binding: *activeGuestBinding("sess_self", now)}
	keys := guestKeys(t)
	owners := channelroute.GuestOccupants(topics, keys, now, ttl)

	// Another writer binds the topic key to a live foreign session after the snapshot.
	topics.Entities["topic_b"] = assistantwire.ChannelTopic{Generation: 1, Binding: *activeGuestBinding("sess_other", now)}
	topics.Aliases[guestTKey] = "topic_b"

	_, ok := channelroute.GuestCommit(topics, keys, owners, "topic_a", now, ttl)
	if ok {
		t.Fatal("commit must fail when ownership changed between inspection and write")
	}
	if topics.Aliases[guestTKey] != "topic_b" {
		t.Fatalf("failed commit mutated aliases: %+v", topics.Aliases)
	}
}

func TestGuestCommitBindsFirstTimeAndRepeatsSameSession(t *testing.T) {
	now := time.Now().UTC()
	ttl := channelroute.ThreadsKeepFor
	keys := guestKeys(t)

	t.Run("first binding creates one topic and both aliases", func(t *testing.T) {
		topics := &assistantwire.ChannelTopics{
			Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{},
			Aliases:  map[string]assistantwire.ChannelTopicID{},
		}
		owners := channelroute.GuestOccupants(topics, keys, now, ttl)
		if !channelroute.GuestAdmit(owners, "sess_new") {
			t.Fatalf("first binding denied: %+v", owners)
		}
		next, ok := channelroute.GuestCommit(topics, keys, owners, "topic_new", now, ttl)
		if !ok {
			t.Fatal("first commit failed")
		}
		if next.Aliases[guestDKey] != "topic_new" || next.Aliases[guestTKey] != "topic_new" {
			t.Fatalf("aliases = %+v, want both on topic_new", next.Aliases)
		}
		if len(next.Entities) != 1 {
			t.Fatalf("entities = %d, want 1", len(next.Entities))
		}
	})

	t.Run("repeat on the same topic keeps one entity and both aliases", func(t *testing.T) {
		topics := guestTopicsWith(activeGuestBinding("sess_self", now), map[string]assistantwire.ChannelTopicID{
			guestDKey: "topic_x", guestTKey: "topic_x",
		})
		owners := channelroute.GuestOccupants(topics, keys, now, ttl)
		next, ok := channelroute.GuestCommit(topics, keys, owners, "topic_x", now, ttl)
		if !ok {
			t.Fatal("same-session commit failed")
		}
		if next.Aliases[guestDKey] != "topic_x" || next.Aliases[guestTKey] != "topic_x" || len(next.Entities) != 1 {
			t.Fatalf("repeat changed shape: %+v", next)
		}
	})
}
