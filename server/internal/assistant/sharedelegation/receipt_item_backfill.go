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
