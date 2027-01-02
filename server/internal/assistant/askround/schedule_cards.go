package askround

import (
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolcaps"
)

// ScheduleCards counts a session's cards without changing what the owner sees.
// A resumable flag alone is not enough: only the live manager's own async ask
// for this occurrence may be ignored alongside its work and review notices.
func ScheduleCards(views []fleetstate.ActiveCardView, session string, async func(proto.Interaction) bool) (int, bool) {
	n := 0
	for _, v := range views {
		if v.SessionID() != session {
			continue
		}
		ix := v.Ix()
		if !cardpolicy.ManagerOwnedQuestion(string(ix.Kind), toolcaps.ForQuestion(ix.ToolName)) &&
			(ix.Kind != proto.IxQuestion || !ix.AskedWithoutWaiting() || !ix.NoHandBack ||
				v.Codex() || v.Claimed() || v.HasPrepared() || !async(ix)) {
			return 0, false
		}
		n++
	}
	return n, true
}
