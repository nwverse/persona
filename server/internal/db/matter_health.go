package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Only follow open links. A job on the step being accepted disappears
// from the graph after acceptance and cannot justify that acceptance.
const openMatterNodes = `SELECT id,part_of FROM todos WHERE done_at IS NULL
 AND kind <> 'concern' AND item_type IS DISTINCT FROM 'personal'
 AND NOT starts_with(id,'todo_ask_') AND NOT starts_with(id,'todo_od_')`

const activeJob = `j.enabled AND NOT j.shadow AND j.alert_state='healthy'
 AND j.observed_state IN ('running','resting')`

func (d *DB) MatterJobContinues(ctx context.Context, root, closing string) (bool, error) {
	var ok bool
	err := d.QueryRow(ctx, `WITH RECURSIVE nodes AS (`+openMatterNodes+` AND id<>$2),
 tree(id) AS (SELECT id FROM nodes WHERE id=$1 AND part_of=''
 UNION ALL SELECT n.id FROM nodes n JOIN tree p ON n.part_of=p.id)
 SELECT EXISTS(SELECT FROM tree JOIN supervised_jobs j ON j.todo_id=tree.id WHERE `+activeJob+`)`, root, closing).Scan(&ok)
	return ok, err
}

// ReconcileMatters updates transitions only. A new child not yet seen by
// the watch makes negative evidence inconclusive until the next pass.
func (d *DB) ReconcileMatters(ctx context.Context, seen, live []string, complete bool) error {
	lease := d.WriterLease()
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `WITH RECURSIVE nodes AS (`+openMatterNodes+`),
 tree(root,id) AS (
 SELECT n.id,n.id FROM nodes n JOIN matter_contracts m ON m.todo_id=n.id
 JOIN todo_supervision s ON s.todo_id=n.id AND s.supervisor<>''
 WHERE n.part_of='' AND m.invariant_state<>'closed'
 UNION ALL SELECT p.root,n.id FROM nodes n JOIN tree p ON n.part_of=p.id),
 verdict AS (SELECT root, CASE
 WHEN bool_or(t.id=ANY($2::text[]) OR j.id IS NOT NULL) THEN 'ok'
 WHEN $3 AND bool_and(t.id=ANY(coalesce($1::text[],ARRAY[]::text[]))) THEN 'violation' END AS state
 FROM tree t LEFT JOIN supervised_jobs j ON j.todo_id=t.id AND `+activeJob+`
 GROUP BY root)
 UPDATE matter_contracts m SET invariant_state=v.state,updated_at=now()
 FROM verdict v WHERE m.todo_id=v.root AND m.invariant_state<>v.state
 AND m.invariant_state<>'closed' AND (m.invariant_state<>'escalated' OR v.state='ok')`, seen, live, complete)
		return err
	})
}

type MatterHealthRow struct {
	Kind, ID, Owner, Origin, Destination, Title, State, Reason string
	Since                                                      time.Time
}

// MatterHealth reads both inventories in one snapshot. Never select probe
// payloads, summaries or credentials into conversation context.
func (d *DB) MatterHealth(ctx context.Context, overdue time.Time) ([]MatterHealthRow, error) {
	rows, err := d.pool.Query(ctx, `WITH nodes AS (`+openMatterNodes+`)
 SELECT 'matter' AS kind,t.id,s.supervisor,t.origin,'' AS destination,t.title,m.invariant_state,'' AS reason,m.updated_at
 FROM nodes n JOIN todos t USING(id) JOIN matter_contracts m ON m.todo_id=n.id
 JOIN todo_supervision s ON s.todo_id=n.id AND s.supervisor<>''
 WHERE n.part_of='' AND m.invariant_state<>'closed'
 UNION ALL SELECT 'handoff',t.id,h.from_conversation,t.origin,h.to_conversation,t.title,'overdue','',h.updated_at
 FROM matter_handoffs h JOIN nodes n ON n.id=h.todo_id JOIN todos t ON t.id=n.id
 WHERE h.acked_at IS NULL AND h.updated_at <= $1
 UNION ALL SELECT 'job',j.id,j.supervisor_id,coalesce(t.origin,''),coalesce(s.supervisor,''),j.title,
 CASE WHEN `+activeJob+` THEN 'ok' WHEN j.alert_state='healthy' THEN j.observed_state ELSE j.alert_state END,
 j.reason_code,coalesce(j.incident_opened_at,j.last_progress_at,j.updated_at)
 FROM supervised_jobs j LEFT JOIN todos t ON t.id=j.todo_id LEFT JOIN todo_supervision s ON s.todo_id=t.id
 WHERE j.enabled AND NOT j.shadow AND j.observed_state<>'completed' AND j.alert_state<>'completed'
 ORDER BY 9,2`, overdue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[MatterHealthRow])
}
