package claimstore_test

import (
	"github.com/nwverse/persona/server/internal/assistant/conversation/frontlane"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
)

// The front lane finds its claims on the manager's store (assistant/route.go), which carries this package's Store.
var _ frontlane.Store = (*repositorystore.Store)(nil)
