package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type pageOperationKey struct{}

func settlePageOperation(ctx context.Context, tx pgx.Tx, update AssistantPageUpdate, version int64) error {
	if update.By.Kind != AssistantPageByAgent || update.By.Session == "" || update.By.Machine == "" {
		return ErrVersionConflict
	}
	tag, err := tx.Exec(ctx, `UPDATE operation_receipts AS receipt
		SET terminal_status = 'committed', result_version = $1
		FROM assistant_page_actions AS tap
		WHERE receipt.entity_kind = 'page_action' AND receipt.terminal_status = 'pending'
			AND receipt.result_ref = tap.id AND tap.id = $2 AND tap.page_id = $3
			AND tap.status = 'sent' AND tap.target_machine = $4 AND tap.target_conversation = $5
			AND receipt.tenant_scope = $6`,
		version, update.ReplyToAction, update.ID, update.By.Machine, update.By.Session, assistantwire.AssistantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrVersionConflict
	}
	return nil
}

func WithPageOperation(ctx context.Context, op *Operation) context.Context {
	if op == nil {
		return ctx
	}
	return context.WithValue(ctx, pageOperationKey{}, op)
}

func (d *DB) pageMutationTx(ctx context.Context, id string, locked bool, write func(pgx.Tx) error) error {
	op, _ := ctx.Value(pageOperationKey{}).(*Operation)
	if op == nil {
		return d.pagesTx(ctx, locked, write)
	}
	return d.pagesTx(ctx, locked, func(tx pgx.Tx) error {
		return op.apply(ctx, tx, func() (string, int64, error) {
			page, err := lockAssistantPage(ctx, tx, id)
			if err != nil {
				return "", 0, err
			}
			if err := op.CheckVersion(page.Version); err != nil {
				return "", 0, err
			}
			if err := write(tx); err != nil {
				return "", 0, err
			}
			var version int64
			err = tx.QueryRow(ctx, `SELECT version FROM assistant_pages WHERE id=$1`, id).Scan(&version)
			if errors.Is(err, pgx.ErrNoRows) {
				return id, page.Version, nil
			}
			return id, version, err
		})
	})
}
