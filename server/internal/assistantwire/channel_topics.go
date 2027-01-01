package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

type ChannelTopicID string

type ChannelThreadBinding struct {
	// Main follows the current main conversation instead of pinning a machine and session.
	Main      bool              `json:"main,omitempty"`
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	At        time.Time         `json:"at"`
}

type ChannelTopic struct {
	Generation    uint64               `json:"generation"`
	Binding       ChannelThreadBinding `json:"binding"`
	StructuredKey string               `json:"structured_key,omitempty"`
}

type ChannelTopics struct {
	Entities map[ChannelTopicID]ChannelTopic `json:"entities"`
	Aliases  map[string]ChannelTopicID       `json:"aliases"`
}
