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

// MirrorReceiptItemID copies a logical-root owner receipt onto the physical segment pair that reported an echo.
// App and channel sends are recorded under the logical root (rootMachine/rootSession), while the share projection
// loads receipts per physical segment, so a segment ordinal >= 2 would otherwise miss the receipt. The copy carries
// itemID directly and is write-once per (machine, session, client_msg_id); the root row's item_id is deliberately
// left untouched for a seg2+ echo so its stem cannot pollute the seg1 root key. The statement runs through db.Querier
// to keep SQL out of the frozen db root.
func MirrorReceiptItemID(ctx context.Context, q db.Querier, rootMachine, rootSession, clientMsgID, itemID, physMachine, physSession string) error {
	if q == nil || rootMachine == "" || rootSession == "" || physMachine == "" || physSession == "" ||
		clientMsgID == "" || clientMsgID == assistantshare.FirstTurnReceiptKey || itemID == "" ||
		(rootMachine == physMachine && rootSession == physSession) {
		return nil
	}
	_, err := q.Exec(ctx,
		`INSERT INTO assistant_share_receipts
			(machine_id, session_id, client_msg_id, item_id, owner_typed_text, content_digest, created_at)
		 SELECT $1, $2, client_msg_id, $3, owner_typed_text, content_digest, created_at
		 FROM assistant_share_receipts
		 WHERE machine_id = $4 AND session_id = $5 AND client_msg_id = $6
		 ON CONFLICT (machine_id, session_id, client_msg_id) DO NOTHING`,
		physMachine, physSession, itemID, rootMachine, rootSession, clientMsgID)
	return err
}

// ClaimSegmentReceiptItemID write-once binds a fallback claim to a later physical segment by inserting the mirror
// row directly from the logical-root receipt. It returns true only when the mirror row was inserted, so concurrent
// claims on the same (segment pair, client_msg_id) lose. The root row is not updated for a seg2+ claim, keeping its
// bare item_id from matching seg1 items.
func ClaimSegmentReceiptItemID(ctx context.Context, q db.Querier, rootMachine, rootSession, clientMsgID, itemID, physMachine, physSession string) (bool, error) {
	if q == nil || rootMachine == "" || rootSession == "" || physMachine == "" || physSession == "" ||
		clientMsgID == "" || clientMsgID == assistantshare.FirstTurnReceiptKey || itemID == "" ||
		(rootMachine == physMachine && rootSession == physSession) {
		return false, nil
	}
	tag, err := q.Exec(ctx,
		`INSERT INTO assistant_share_receipts
			(machine_id, session_id, client_msg_id, item_id, owner_typed_text, content_digest, created_at)
		 SELECT $1, $2, client_msg_id, $3, owner_typed_text, content_digest, created_at
		 FROM assistant_share_receipts
		 WHERE machine_id = $4 AND session_id = $5 AND client_msg_id = $6
		 ON CONFLICT (machine_id, session_id, client_msg_id) DO NOTHING`,
		physMachine, physSession, itemID, rootMachine, rootSession, clientMsgID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
