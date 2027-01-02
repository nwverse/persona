package transcriptindex

import "github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"

// ContextWindowOf is modelswitch.ContextWindowOf for the Cursor bridge, which is being split on its own; it goes with
// that caller.
func ContextWindowOf(model string, recorded, used int) int {
	return modelswitch.ContextWindowOf(model, recorded, used)
}
