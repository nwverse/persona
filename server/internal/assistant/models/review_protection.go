package models

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// reviewProtection records that pipeline reviews rely on prompt instructions now that hard read-only dispatch
// enforcement is retired.
func reviewProtection(_ bool) string {
	return assistantwire.ReadonlyModeInstructions
}
