package models

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// holdsReadonly reports whether the launcher a launch resolved to can be held to read-only on machine: its runtime
// is declared to (launchadapt), or claims to there, and the launcher itself does not refuse it. A node that finds it cannot
// after all refuses the start (rolepipeline.ReviewOnInstructions).
func (d *ExecDecl) holdsReadonly(machine string, wire assistantwire.ResolvedLaunchWire) bool {
	return !slices.Contains(d.readonlyUnsupported[machine], cmp.Or(wire.LegacyLauncher, wire.Runtime)) &&
		(wire.Runtime == "cursor" || wire.Runtime != "agy" && !proto.IsWorkAgentType(wire.Runtime) || slices.Contains(d.enforcedReadonlyRuntimes[machine], wire.Runtime))
}

// reviewProtection is what holds a pipeline review back, as its launch records it. The owner's readonly_mode has no say:
// a review is always held where its Agent can be.
func reviewProtection(held bool) string {
	if held {
		return permissions.ReadonlySandbox
	}
	return assistantwire.ReadonlyModeInstructions
}
