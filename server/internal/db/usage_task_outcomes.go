package db

import "context"

// TodoSupervisionReviewsByIDs returns the supervision review ledger columns
// needed by usage task outcomes for the requested todo IDs. Narrowing by the
// primary-key ANY($1) set and skipping unrelated JSON columns (owner_work,
// criteria, waits, auto_review, investigation_findings) avoids full-table scans
// of historical supervision ledgers.
func (d *DB) TodoSupervisionReviewsByIDs(ctx context.Context, todoIDs []string) ([]TodoSupervisionRow, error) {
	if len(todoIDs) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT todo_id, state, round, reviews, updated_at
		FROM todo_supervision
		WHERE todo_id = ANY($1)`, todoIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TodoSupervisionRow, 0, len(todoIDs))
	for rows.Next() {
		var r TodoSupervisionRow
		if err := rows.Scan(&r.TodoID, &r.State, &r.Round, &r.Reviews, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
