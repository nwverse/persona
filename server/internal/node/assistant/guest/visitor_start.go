package guest

import (
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// ClaimVisitor reserves only a new session with a valid identity.
func ClaimVisitor(rows *record.Store, id string, before map[string]bool, start recordwire.VisitorStart, valid bool) error {
	if before == nil || before[id] || !valid || !rows.ReserveVisitor(id, start) {
		return nodekit.ErrVisitorMismatch
	}
	return nil
}
