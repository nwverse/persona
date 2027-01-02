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

// segmentMirrorCTE atomically locks the logical-root receipt row with a non-matchable segment sentinel and inserts
// the physical-segment mirror row carrying the real stem. The root UPDATE is the session-wide write-once lock: only
// the first claim for a client message (root item_id still empty) proceeds, so a later segment cannot reuse the same
// receipt. The mirror insert is idempotent on the physical pair's client_msg_id.
const segmentMirrorCTE = `
WITH locked AS (
	UPDATE assistant_share_receipts
	SET item_id = $7
	WHERE machine_id = $4 AND session_id = $5 AND client_msg_id = $6 AND item_id = ''
	RETURNING client_msg_id, owner_typed_text, content_digest, created_at
)
INSERT INTO assistant_share_receipts
	(machine_id, session_id, client_msg_id, item_id, owner_typed_text, content_digest, created_at)
SELECT $1, $2, client_msg_id, $3, owner_typed_text, content_digest, created_at
FROM locked
ON CONFLICT (machine_id, session_id, client_msg_id) DO NOTHING`

// MirrorReceiptItemID writes a seg2+ echo bind: it atomically marks the logical-root row with a segment sentinel and
// copies the receipt onto the physical segment pair with the real stem. It is best-effort and does not report a win;
// the CTE itself is the same lock used by fallback claims. The statement runs through db.Querier.
func MirrorReceiptItemID(ctx context.Context, q db.Querier, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) error {
	if q == nil || rootMachine == "" || rootSession == "" || physMachine == "" || physSession == "" ||
		clientMsgID == "" || clientMsgID == assistantshare.FirstTurnReceiptKey || itemID == "" || segID == "" ||
		(rootMachine == physMachine && rootSession == physSession) {
		return nil
	}
	sentinel := assistantshare.SegmentClaimSentinel(segID, itemID)
	_, err := q.Exec(ctx, segmentMirrorCTE,
		physMachine, physSession, itemID, rootMachine, rootSession, clientMsgID, sentinel)
	return err
}

// ClaimSegmentReceiptItemID write-once binds a fallback claim to a later physical segment. It returns true only when
// the root row was empty and the segment mirror was inserted; a root row already bound (another segment or a real
// stem) makes the CTE update zero rows and the claim lose.
func ClaimSegmentReceiptItemID(ctx context.Context, q db.Querier, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) (bool, error) {
	if q == nil || rootMachine == "" || rootSession == "" || physMachine == "" || physSession == "" ||
		clientMsgID == "" || clientMsgID == assistantshare.FirstTurnReceiptKey || itemID == "" || segID == "" ||
		(rootMachine == physMachine && rootSession == physSession) {
		return false, nil
	}
	sentinel := assistantshare.SegmentClaimSentinel(segID, itemID)
	tag, err := q.Exec(ctx, segmentMirrorCTE,
		physMachine, physSession, itemID, rootMachine, rootSession, clientMsgID, sentinel)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
