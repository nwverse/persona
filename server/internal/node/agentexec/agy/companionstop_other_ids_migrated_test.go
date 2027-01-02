package agy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
)

// companionStopOtherIDRow is the node root testkit's agyTestRow fixture value: an
// ordinary pane-derived row id, not an agy-<conversation-uuid> companion id.
const companionStopOtherIDRow = "agy-w1-p1"

// Ids outside the companion shape pass through untouched so every existing stop path is byte-for-byte
// the same call. The node adapter binds CompanionStopDeps.ConversationID to
// panebind.ConversationID(id, "agy"); only that port is reached before a non-companion id is returned unchanged.
func TestResolveAgyCompanionStopPassesOtherIDs(t *testing.T) {
	deps := CompanionStopDeps{
		ConversationID: func(id string) (string, bool) {
			return panebind.ConversationID(id, AgentName)
		},
	}
	for _, id := range []string{companionStopOtherIDRow, "agent-live-hex-id", "11111111-2222-4333-8444-555555555555", ""} {
		verdict := CompanionStopResolve(deps, id, false)
		if verdict.Refuse || verdict.StopID != id {
			t.Fatalf("resolve(%q) = %q, %v; want %q unchanged", id, verdict.StopID, verdict.Message, id)
		}
	}
}
