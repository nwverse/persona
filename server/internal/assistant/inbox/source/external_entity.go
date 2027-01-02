package source

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
)

// EntityReconContext reads the current routing/visibility facts the external entity state rules need.
func (d *Desk) EntityReconContext(ctx context.Context) EntityStates {
	if d.entity == nil {
		return EntityStates{}
	}
	return d.entity(ctx)
}

// ReconcileExternalEntityState ends the external entities of one item and saves the writes. It reports whether writes
// were saved; the caller owns waking the next pass.
func (d *Desk) ReconcileExternalEntityState(ctx context.Context, r ledger.Ref) bool {
	if r.ID() == "" {
		return false
	}
	writes := d.Ended(r, d.EntityReconContext(ctx), time.Now())
	if len(writes) == 0 {
		return false
	}
	d.book.SaveWrites(ctx, writes, "its external entity state")
	return true
}
