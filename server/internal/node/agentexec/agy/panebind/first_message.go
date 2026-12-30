package panebind

import (
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// TookFirstMessage reports whether status proves the agent took its typed first message.
// Orca's terminal.agentStatus reports an idle agy, which reads done, so it proves nothing there (#11345).
func TookFirstMessage(agent, hostKind, status string) bool {
	switch status {
	case proto.StatusWorking, proto.StatusBlocked:
		return true
	case proto.StatusDone:
		return !(agent == agentName && hostKind == host.Orca)
	default:
		return false
	}
}
