package todohistory

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReviewsForWrite runs under the existing todo lock, including acceptance.
func ReviewsForWrite(ctx context.Context, tx pgx.Tx, id string, raw []byte, state string, round int, auto []byte) ([]byte, []byte, error) {
	if raw != nil && len(raw) == 0 {
		return nil, nil, corrupt
	}
	if len(auto) == 0 {
		auto = nil
	}
	var prior, meta []byte
	var undoRound int
	err := tx.QueryRow(ctx, `SELECT reviews,history_cursor,
 CASE WHEN state='rework' AND $2='pending_review' AND round=$3+1
  AND auto_review->>'state'='blocking' AND coalesce(auto_review->>'id','') <> ''
  AND auto_review->>'id'=$4::jsonb->>'id'
  AND $4::jsonb->>'state'='blocking' THEN round ELSE 0 END
 FROM todo_supervision WHERE todo_id=$1 FOR UPDATE`, id, state, round, auto).Scan(&prior, &meta, &undoRound)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, err
	}
	return prepare(ctx, tx, Reviews, id, raw, prior, meta, undoRound)
}

func CreateBrief(ctx context.Context, tx pgx.Tx, id string, brief, state []byte, created, updated time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO task_briefs (id,brief,created_at,updated_at) VALUES ($1,$2,$3,$4) ON CONFLICT (id) DO NOTHING`, id, brief, created, updated)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if len(state) == 0 {
		return true, nil
	}
	ok, err := PutBrief(ctx, tx, id, state, updated, "")
	if err == nil && !ok {
		return false, corrupt
	}
	return ok, err
}

// PutBrief preserves the dispatch membership guard and locks the previous
// state before allocating positions. Missing parents never produce segments.
func PutBrief(ctx context.Context, tx pgx.Tx, id string, state []byte, at time.Time, todo string) (bool, error) {
	var old, meta []byte
	err := tx.QueryRow(ctx, `SELECT state->'log',history_cursor FROM task_briefs WHERE id=$1
  AND ($2::text='' OR EXISTS (SELECT 1 FROM task_brief_todos WHERE todo_id=$2 AND brief_id=$1)) FOR UPDATE`, id, todo).Scan(&old, &meta)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(state, &doc) != nil || doc == nil {
		return false, corrupt
	}
	hot, next, err := prepare(ctx, tx, Brief, id, doc["log"], old, meta, 0)
	if err != nil {
		return false, err
	}
	if _, ok := doc["log"]; ok {
		doc["log"] = hot
		state, err = json.Marshal(doc)
		if err != nil {
			return false, err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE task_briefs SET state=$2, updated_at=$3,history_cursor=$4 WHERE id=$1
  AND ($5::text='' OR EXISTS (SELECT 1 FROM task_brief_todos WHERE todo_id=$5 AND brief_id=$1))`, id, state, at, next, todo)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, corrupt
	}
	return true, nil
}
