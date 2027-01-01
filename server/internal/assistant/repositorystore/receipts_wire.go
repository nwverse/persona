package repositorystore

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/db"
)

// BackfillReceiptItemID is the composition adaptation for the owner-receipt item-id write-once backfill: the SQL
// lives in the sharedelegation domain package and runs over the guarded db executor, keeping the frozen db root and
// the assistant root package untouched.
func (s *Store) BackfillReceiptItemID(ctx context.Context, machine, session, clientMsgID, itemID string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	_, err := sharedelegation.BackfillReceiptItemID(ctx, db.NewExecutor(s.DB), machine, session, clientMsgID, itemID)
	return err
}
