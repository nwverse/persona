package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ApplyPromiseReceipts accepts only fixed action categories. Check the seat
// in the writing transaction so even a failed directory lookup cannot expose
// a space summary. The session is a lookup parameter only.
func (d *DB) ApplyPromiseReceipts(ctx context.Context, scope, session string, pending map[string]string, resolved []string) error {
	lease := d.WriterLease()
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		if len(resolved) > 0 {
			if _, err := tx.Exec(ctx, "DELETE FROM promise_receipts WHERE scope_hash=$1 AND fingerprint=ANY($2)", scope, resolved); err != nil {
				return err
			}
		}
		if len(pending) == 0 {
			return nil
		}
		hashes, labels := make([]string, 0, len(pending)), make([]string, 0, len(pending))
		for hash, label := range pending {
			hashes = append(hashes, hash)
			labels = append(labels, label)
		}
		_, err := tx.Exec(ctx, `INSERT INTO promise_receipts(scope_hash,fingerprint,pending,action_summary)
 SELECT $1,h,1,CASE WHEN EXISTS(SELECT FROM assistant_supervisors WHERE conversation_id=$2 AND scope='space') THEN '' ELSE label END
 FROM unnest($3::text[], $4::text[]) AS items(h,label)
 ON CONFLICT (scope_hash,fingerprint) DO NOTHING`, scope, session, hashes, labels)
		return err
	})
}

// PromiseReceipts returns the full count even when only a few references fit.
func (d *DB) PromiseReceipts(ctx context.Context, scope string) (int, []string, []string, error) {
	var count int
	var ids, labels []string
	err := d.QueryRow(ctx, `SELECT COALESCE(sum(pending),0),array_agg(left(fingerprint,12) ORDER BY fingerprint) FILTER (WHERE n<=6),
 array_agg(action_summary ORDER BY fingerprint) FILTER (WHERE n<=6)
 FROM (SELECT *,row_number() OVER (ORDER BY fingerprint) n FROM promise_receipts WHERE scope_hash=$1) r`, scope).Scan(&count, &ids, &labels)
	return count, ids, labels, err
}
