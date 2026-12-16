package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// MatterContract reads the root projection. An absent row (including a task
// promoted by a legacy writer) is distinct from a self-contained contract.
func (d *DB) MatterContract(ctx context.Context, root string) (state string, single bool, err error) {
	err = d.QueryRow(ctx, "SELECT invariant_state, self_contained FROM matter_contracts WHERE todo_id=$1", root).Scan(&state, &single)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return
}

// RegisterMatterHandoff retries the same transfer without losing its receipt.
// A change of destination must be acknowledged by the new recipient.
func (d *DB) RegisterMatterHandoff(ctx context.Context, step, from, to string) error {
	lease := d.WriterLease()
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO matter_handoffs (todo_id,from_conversation,to_conversation)
 SELECT id,$2,$3 FROM todos WHERE id=$1 AND part_of<>'' AND done_at IS NULL AND $2<>'' AND $3<>'' AND $2<>$3
 ON CONFLICT (todo_id) DO UPDATE SET from_conversation=$2,to_conversation=$3,updated_at=now(),
 acked_at=CASE WHEN matter_handoffs.from_conversation=$2 AND matter_handoffs.to_conversation=$3 THEN matter_handoffs.acked_at END`, step, from, to)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrTodoNotFound
		}
		return err
	})
}

// AckMatterHandoff accepts only the current receiving conversation.
func (d *DB) AckMatterHandoff(ctx context.Context, step, to string, at time.Time) error {
	lease := d.WriterLease()
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE matter_handoffs SET acked_at=COALESCE(acked_at,$3),updated_at=now()
 WHERE todo_id=$1 AND to_conversation=$2 AND to_conversation<>''`, step, to, at)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrTodoNotFound
		}
		return err
	})
}
