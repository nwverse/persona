package taskapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ListedSideStatus returns "gone" when a listed session is deleted or no longer an assistant
// conversation, "archived" when it is archived, or "" when it appears live.
func ListedSideStatus(c proto.Session) string {
	if c.IsDeleted() || !c.Assistant {
		return "gone"
	}
	if c.Archived {
		return "archived"
	}
	return ""
}

// SideRuntimeInventoryReady reports whether list contains real (non-placeholder) local assistant
// sessions complete enough to prove that absent conversation id (or explicit runtime) is gone.
// File-backed Claude conversations are listed independently from the Antigravity runtime, so
// seeing only Claude assistant sessions cannot prove an agy conversation is gone while zero real
// agy assistant sessions are listed. Synthetic LogicalPlaceholder rows and remote-projected rows
// never prove the local node's physical inventory is ready.
func SideRuntimeInventoryReady(id, runtime string, list []proto.Session) bool {
	if runtime == "agy" || strings.HasPrefix(id, "agy-") {
		for _, c := range list {
			if c.LogicalPlaceholder || !c.Assistant || c.ExecutionMachineID() != "" {
				continue
			}
			if c.Agent == "agy" || strings.HasPrefix(c.SessionID, "agy-") {
				return true
			}
		}
		return false
	}
	for _, c := range list {
		if !c.LogicalPlaceholder && c.Assistant && c.ExecutionMachineID() == "" {
			return true
		}
	}
	return false
}

// ReviewChecksHaveEvidence reports whether at least one review check is met with non-empty evidence.
func ReviewChecksHaveEvidence(checks []assistantwire.ReviewCheck) bool {
	return slices.ContainsFunc(checks, func(c assistantwire.ReviewCheck) bool {
		return c.Met && strings.TrimSpace(c.Evidence) != ""
	})
}
