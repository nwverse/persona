package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
)

// CleanContextQuery removes channel/delivery scaffolding from an assistant.context query before
// the node applies its byte limit. Owner-provenance text is preserved so the hub can keep classifying
// a pasted envelope as the owner's own words.
func CleanContextQuery(raw string) string {
	return strings.TrimSpace(compat.StripSystemEnvelopePreservingOwner(raw))
}
