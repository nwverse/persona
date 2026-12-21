package spaceprofileadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// RecallFailure is the shared invalid/refused failure used by the internal
// adapter while the Manager Recall contract remains private.
func RecallFailure() fail.Fail {
	_, failure := outcome.Unpack(spaceprofile.ParseSlug("/"))
	return failure
}
