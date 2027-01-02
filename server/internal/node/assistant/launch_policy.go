package assistant

import "github.com/nwverse/persona/server/internal/proto"

// BoundaryLaunchKeeper is the minimal policy-store surface keepLaunch needs.
type BoundaryLaunchKeeper interface {
	Keep(string, proto.AssistantWriteBoundary)
}

// KeepLaunchBoundary records a process's launch boundary for Claude and
// Codex processes only.
func KeepLaunchBoundary(store BoundaryLaunchKeeper, id, agent string, policy proto.AssistantWriteBoundary) {
	if agent == "claude" || agent == "codex" {
		store.Keep(id, policy)
	}
}
