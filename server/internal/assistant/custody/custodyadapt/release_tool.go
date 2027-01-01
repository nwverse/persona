package custodyadapt

import "github.com/nwverse/persona/server/internal/assistant/custody"

// ReleaseForTool maps the two manager agent-control tools to their existing custody operation. The zero Release means
// the tool has no custody-release flow. The root normalizes aliases and still verifies caller, target and chain.
func ReleaseForTool(tool string) custody.Release {
	switch tool {
	case "agent_interrupt":
		return custody.ReleaseStop()
	case "agent_archive":
		return custody.ReleaseClose()
	default:
		var none custody.Release
		return none
	}
}
