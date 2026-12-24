package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// CodeHandoff is one row of code_handoffs (internal/devices/codehandoff, docs/server/code-handoff.md).
type CodeHandoff struct {
	ID            string
	Phase         string
	TodoID        string
	SourceMachine string
	TargetMachine string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	ExpiresAt     time.Time
	Revision      int64
	Detail        json.RawMessage
}

const codeHandoffColumns = `id, phase, todo_id, source_machine, target_machine, created_at, updated_at, expires_at, revision, detail`

// AddCodeHandoff inserts h as revision 1.
func (d *DB) AddCodeHandoff(ctx context.Context, h CodeHandoff) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO code_handoffs (id, phase, todo_id, source_machine, target_machine, expires_at, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, h.ID, h.Phase, h.TodoID, h.SourceMachine, h.TargetMachine, h.ExpiresAt, h.Detail)
	return err
}

// UpdateCodeHandoff writes h's phase and detail when the row is still at h.Revision; false when it is not.
func (d *DB) UpdateCodeHandoff(ctx context.Context, h CodeHandoff) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE code_handoffs SET phase = $3, detail = $4, revision = revision + 1, updated_at = now()
		WHERE id = $1 AND revision = $2`, h.ID, h.Revision, h.Phase, h.Detail)
	return tag.RowsAffected() == 1, err
}

// CodeHandoff is one row; false when there is none.
func (d *DB) CodeHandoff(ctx context.Context, id string) (CodeHandoff, bool, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+codeHandoffColumns+` FROM code_handoffs WHERE id = $1`, id)
	if err != nil {
		return CodeHandoff{}, false, err
	}
	h, err := pgx.CollectExactlyOneRow(rows, scanCodeHandoff)
	if errors.Is(err, pgx.ErrNoRows) {
		return CodeHandoff{}, false, nil
	}
	return h, err == nil, err
}

// CodeHandoffs are the rows still open (every one) and the latest closed ones, newest first, at most limit of these.
func (d *DB) CodeHandoffs(ctx context.Context, limit int) ([]CodeHandoff, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+codeHandoffColumns+` FROM code_handoffs WHERE phase NOT IN ('deleted', 'failed')
		UNION ALL (SELECT `+codeHandoffColumns+` FROM code_handoffs WHERE phase IN ('deleted', 'failed') ORDER BY created_at DESC, id LIMIT $1)
		ORDER BY created_at DESC, id`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanCodeHandoff)
}

func scanCodeHandoff(r pgx.CollectableRow) (h CodeHandoff, err error) {
	err = r.Scan(&h.ID, &h.Phase, &h.TodoID, &h.SourceMachine, &h.TargetMachine, &h.CreatedAt, &h.UpdatedAt, &h.ExpiresAt, &h.Revision, &h.Detail)
	return h, err
}
