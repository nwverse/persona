package channelroute

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/nwverse/persona/server/internal/channel"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// RestoreTopics imports older writes. Rows bound to the same conversation supply evidence of shared identity.
// Each import gets a fresh seed because the legacy rows cannot attest to the identity of an in-flight receipt.
func RestoreTopics(rows map[string]*assistantwire.ChannelThreadBinding, seed assistantwire.ChannelTopicID) *assistantwire.ChannelTopics {
	b := newTopics()
	byConversation := make(map[[2]string]assistantwire.ChannelTopicID)
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		binding := rows[key]
		if key == "" || binding == nil || binding.SessionID == "" {
			continue
		}
		conversation := [2]string{string(binding.MachineID), string(binding.SessionID)}
		id := byConversation[conversation]
		if id == "" {
			sum := sha256.Sum256([]byte(string(seed) + key))
			id = assistantwire.ChannelTopicID(hex.EncodeToString(sum[:16]))
			byConversation[conversation] = id
			b.Entities[id] = assistantwire.ChannelTopic{Generation: 1, Binding: *binding}
		}
		topic := b.Entities[id]
		if binding.At.After(topic.Binding.At) {
			topic.Binding = *binding
		}
		if strings.HasPrefix(key, channel.TopicKeyPrefix) {
			topic.StructuredKey = key
		}
		b.Entities[id] = topic
		b.Aliases[key] = id
	}
	return b
}
