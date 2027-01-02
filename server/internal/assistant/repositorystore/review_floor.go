package repositorystore

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The composite assistant store exposes monotonic review-floor persistence through codexq.ReviewFloorUpdater
// backed by db.NewExecutor(s.DB) and db.FencedWriteTx. Wiring this here in repositorystore ensures the
// production manager store persists requires_review=true while keeping the assistant root line budget untouched.

var _ codexq.ReviewFloorUpdater = (*Store)(nil)

// SetInteractionRequiresReview monotonically persists requires_review=true on the exact pending
// interaction occurrence, failing closed with db.ErrNilExecutor when the underlying database is nil or detached.
func (s *Store) SetInteractionRequiresReview(ctx context.Context, ix proto.Interaction) error {
	if s == nil || s.DB == nil {
		return db.ErrNilExecutor
	}
	return codexq.SetInteractionRequiresReviewWithExecutor(ctx, db.NewExecutor(s.DB), ix)
}
