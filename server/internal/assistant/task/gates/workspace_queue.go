package gates

import "github.com/nwverse/persona/server/internal/assistantwire"

// ShouldQueueExistingWorkspace reports whether a task targeting an explicit existing workspace should queue behind
// its occupant. An explicit existing checkout queues by default when an occupant is identified; inferred directories,
// requests with a prerequisite gate, and an occupant that is the task itself are not queued (the caller returns the
// occupied location instead).
//
// mode is the declared workspace mode (assistantwire.WorkspaceMode*; "" when absent), queueOptIn the explicit
// workspace.queue setting, inferred whether the workspace was inferred rather than explicitly named, and the ids are
// the task's own id and the occupying task's id ("" when no occupant is identified).
func ShouldQueueExistingWorkspace(requestGate, mode string, queueOptIn, inferred bool, todoID, ownerID string) bool {
	if requestGate != "" || mode != assistantwire.WorkspaceModeExisting {
		return false
	}
	if ownerID == "" || ownerID == todoID {
		return false
	}
	if queueOptIn {
		return true
	}
	if inferred {
		return false
	}
	return true
}
