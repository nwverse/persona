package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
)

// CleanContextQuery removes channel and delivery scaffolding before the node applies the
// assistant.context query byte limit. Owner-authored provenance survives so the hub can keep
// classifying a pasted envelope as protected user text.
func CleanContextQuery(raw string) string {
	return strings.TrimSpace(compat.StripSystemEnvelopePreservingOwner(raw))
}
