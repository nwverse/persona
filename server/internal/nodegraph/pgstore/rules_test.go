package pgstore_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraph/pgstore"
)

// Store is the PostgreSQL backing of nodegraph's StoreAdapter.
var _ nodegraph.GraphIndexBacking = (*pgstore.Store)(nil)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }
