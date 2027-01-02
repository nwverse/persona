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

// ClaimOwnerReceiptItemID conditionally binds a fallback-claimed receipt to the transcript item stem. It returns
// true only when the write won the row (item_id was still empty), so callers can fail closed on a cross-read race.
func (s *Store) ClaimOwnerReceiptItemID(ctx context.Context, machine, session, clientMsgID, itemID string) (bool, error) {
	if s == nil || s.DB == nil {
		return false, nil
	}
	affected, err := sharedelegation.BackfillReceiptItemID(ctx, db.NewExecutor(s.DB), machine, session, clientMsgID, itemID)
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

// MirrorReceiptItemID copies a logical-root receipt onto the physical segment pair that observed the echo. It is a
// best-effort write-once mirror used by the echo backfill seam.
func (s *Store) MirrorReceiptItemID(ctx context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	return sharedelegation.MirrorReceiptItemID(ctx, db.NewExecutor(s.DB), rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession)
}

// ClaimSegmentReceiptItemID write-once binds a fallback claim to a later physical segment by inserting the mirror
// row directly; it returns false when the segment pair already has a receipt for the client message.
func (s *Store) ClaimSegmentReceiptItemID(ctx context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) (bool, error) {
	if s == nil || s.DB == nil {
		return false, nil
	}
	return sharedelegation.ClaimSegmentReceiptItemID(ctx, db.NewExecutor(s.DB), rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession)
}
