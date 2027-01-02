package sharedelegation

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/db"
)

// BackfillReceiptItemID writes a transcript line id onto an owner receipt that was recorded before the node could
// echo its line. It is write-once: a receipt that already has an item_id is never overwritten, and the reserved
// first-turn key is not a transcript item. The caller supplies the machine/session pair the receipt was recorded
// under; logical-segment and machine-alias callers try every known pair.
//
// It returns the number of rows updated (0 when the row was absent or already numbered). The statement runs through
// db.Querier so persistence stays in this domain package rather than adding another method to the frozen db root.
func BackfillReceiptItemID(ctx context.Context, q db.Querier, machine, session, clientMsgID, itemID string) (int64, error) {
	if q == nil || machine == "" || session == "" || clientMsgID == "" ||
		clientMsgID == assistantshare.FirstTurnReceiptKey || itemID == "" {
		return 0, nil
	}
	tag, err := q.Exec(ctx,
		`UPDATE assistant_share_receipts
		 SET item_id = $4
		 WHERE machine_id = $1 AND session_id = $2 AND client_msg_id = $3 AND item_id = ''`,
		machine, session, clientMsgID, itemID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// MirrorReceiptItemID copies a bound logical-root receipt onto the physical segment pair that observed the echo or
// fallback claim. App and channel sends are recorded under the logical root (rootMachine/rootSession), and the
// item-id bind only updates that root row; the share projection loads receipts per physical segment, so a segment
// ordinal >= 2 would otherwise miss the receipt. The copy is write-once per (machine, session, client_msg_id) and
// only mirrors a root row already bound to itemID, so a cleared or old-segment stem can never be copied without its
// verified bind. The statement runs through db.Querier to keep SQL out of the frozen db root.
func MirrorReceiptItemID(ctx context.Context, q db.Querier, rootMachine, rootSession, clientMsgID, itemID, physMachine, physSession string) error {
	if q == nil || rootMachine == "" || rootSession == "" || physMachine == "" || physSession == "" ||
		clientMsgID == "" || itemID == "" ||
		(rootMachine == physMachine && rootSession == physSession) {
		return nil
	}
	_, err := q.Exec(ctx,
		`INSERT INTO assistant_share_receipts
			(machine_id, session_id, client_msg_id, item_id, owner_typed_text, content_digest, created_at)
		 SELECT $1, $2, client_msg_id, $3, owner_typed_text, content_digest, created_at
		 FROM assistant_share_receipts
		 WHERE machine_id = $4 AND session_id = $5 AND client_msg_id = $6 AND item_id = $3
		 ON CONFLICT (machine_id, session_id, client_msg_id) DO NOTHING`,
		physMachine, physSession, itemID, rootMachine, rootSession, clientMsgID)
	return err
}
