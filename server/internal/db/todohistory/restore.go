package todohistory

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// RestoreForRollback rehydrates one parent for a manager downgrade. Stop
// writers first, enumerate parents with a non-null history_cursor, and call
// this for each id. A retry after a completed restore is a no-op. Keep the
// newer manager installed if any row fails verification.
func RestoreForRollback(ctx context.Context, store interface {
	Transaction(context.Context, func(pgx.Tx) error) error
}, kind, id string) error {
	lock, update := `SELECT history_cursor FROM todo_supervision WHERE todo_id=$1 FOR UPDATE`,
		`UPDATE todo_supervision SET reviews=$2,history_cursor=NULL WHERE todo_id=$1 AND history_cursor=$3`
	switch kind {
	case Brief:
		lock = `SELECT history_cursor FROM task_briefs WHERE id=$1 FOR UPDATE`
		update = `UPDATE task_briefs SET state=jsonb_set(state,'{log}',$2::jsonb),history_cursor=NULL WHERE id=$1 AND history_cursor=$3`
	case Reviews:
	default:
		return errors.New("unknown history kind")
	}
	return store.Transaction(ctx, func(tx pgx.Tx) error {
		var meta []byte
		if err := tx.QueryRow(ctx, lock, id).Scan(&meta); err != nil {
			return err
		}
		if meta == nil {
			var orphan bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM todo_history_segments WHERE kind=$1 AND entity_id=$2)`, kind, id).Scan(&orphan); err != nil {
				return err
			}
			if orphan {
				return corrupt
			}
			return nil
		}
		c, err := parseCursor(meta)
		if err != nil {
			return err
		}
		full, err := Read(ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if full == nil {
			return corrupt
		}
		tag, err := tx.Exec(ctx, update, id, full, meta)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return corrupt
		}
		tag, err = tx.Exec(ctx, `DELETE FROM todo_history_segments WHERE kind=$1 AND entity_id=$2`, kind, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != c.Count {
			return corrupt
		}
		return nil
	})
}
