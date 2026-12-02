package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func (d *DB) TodoCategoryAssignments(ctx context.Context, ids []string) (map[string]assistantwire.TodoCategoryAssignment, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, COALESCE(category_id, ''), category_source
		FROM todo_category_assignments WHERE todo_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]assistantwire.TodoCategoryAssignment)
	for rows.Next() {
		var id string
		var assignment assistantwire.TodoCategoryAssignment
		if err := rows.Scan(&id, &assignment.CategoryID, &assignment.CategorySource); err != nil {
			return nil, err
		}
		out[id] = assignment
	}
	return out, rows.Err()
}

// SetTodoCategory changes only category metadata. An automatic writer cannot replace a manual row, including a
// deliberately uncategorized one. The to-do must still exist when the assignment is saved.
func (d *DB) SetTodoCategory(ctx context.Context, id string, a assistantwire.TodoCategoryAssignment) (bool, error) {
	if a.CategorySource == "" {
		tag, err := d.pool.Exec(ctx, `DELETE FROM todo_category_assignments WHERE todo_id = $1 AND category_source <> 'manual'`, id)
		return tag.RowsAffected() != 0, err
	}
	err := d.pool.QueryRow(ctx, `INSERT INTO todo_category_assignments (todo_id, category_id, category_source)
		SELECT id, NULLIF($2, ''), $3 FROM todos WHERE id = $1 FOR KEY SHARE
		ON CONFLICT (todo_id) DO UPDATE SET category_id = EXCLUDED.category_id, category_source = EXCLUDED.category_source
		WHERE (todo_category_assignments.category_source <> 'manual' OR EXCLUDED.category_source = 'manual')
		AND (todo_category_assignments.category_id, todo_category_assignments.category_source)
			IS DISTINCT FROM (EXCLUDED.category_id, EXCLUDED.category_source)
		RETURNING todo_id`, id, a.CategoryID, a.CategorySource).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
