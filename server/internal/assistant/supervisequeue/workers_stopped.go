package supervisequeue

import (
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkersStopped says none of the task's active workers still works or holds a card the owner can answer.
// It judges only the sessions it is given; callers must first prove those sessions are complete with
// cardlessAgentsReachable, because taskAgentsIn drops a machine whose session list cannot be read.
func WorkersStopped(agents []proto.Session) bool {
	for _, c := range agents {
		if truth.Pending(c) {
			return false // a real pending card stands for the owner
		}
		if c.State == proto.StateWorking || c.Starting {
			return false // the work goes on; this is not a settled review wait
		}
	}
	return true
}
