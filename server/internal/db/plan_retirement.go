package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// RetireOpenPlans archives idle, unattached proposals in place, preserving
// their history. A successful main rotation shortens the grace period only
// for that conversation. A concurrent edit or start wins the state check.
func (d *DB) RetireOpenPlans(ctx context.Context, mainRotation string, now time.Time) ([]TaskPlanRow, error) {
	idle := 14 * 24 * time.Hour
	if mainRotation != "" {
		idle /= 2
	}
	lease := d.WriterLease()
	var out []TaskPlanRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE task_plans p SET state='dismissed',updated_at=$1
 WHERE state='open' AND greatest(created_at,updated_at)<$2
 AND ($3='' OR conversation=$3)
 AND jsonb_typeof(tasks)='array'
 AND NOT EXISTS(SELECT FROM todos t WHERE t.plan_id=p.id)
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(CASE WHEN jsonb_typeof(tasks)='array' THEN tasks ELSE '[]'::jsonb END) t
 WHERE jsonb_typeof(t)<>'object' OR COALESCE(NULLIF(t->>'todo_id',''),NULLIF(t->>'reuse_todo',''),
 NULLIF(t->>'part_of',''),NULLIF(t->>'reserved_todo_id','')) IS NOT NULL
 OR t->'after'<>'[]'::jsonb OR t ? 'queue')
 RETURNING id,conversation,tasks,state,created_at,updated_at`, now, now.Add(-idle), mainRotation)
		if err != nil {
			return err
		}
		out, err = scanTaskPlans(rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
