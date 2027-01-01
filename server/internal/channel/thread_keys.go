package channel

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"strconv"
)

// Routing keys and their storage budget are shared by admission and state conversion.
const (
	ThreadsKeep    = 500
	TopicKeyPrefix = "v2:topic:"
)

// TopicKey is the route key of the topic topicID in the chat chatID. The length prefix keeps chat and topic identifiers
// unambiguous even when they contain colons.
func TopicKey(chatID, topicID string) string {
	return TopicKeyPrefix + strconv.Itoa(len(chatID)) + ":" + chatID + ":" + topicID
}

// LegacyBindings projects settled conversations for managers that only read the threads field.
func LegacyBindings(b *assistantwire.ChannelTopics) map[string]*assistantwire.ChannelThreadBinding {
	if b == nil {
		return nil
	}
	rows := make(map[string]*assistantwire.ChannelThreadBinding)
	for key, id := range b.Aliases {
		if binding := b.Entities[id].Binding; binding.SessionID != "" {
			rows[key] = &binding
		}
	}
	return rows
}
