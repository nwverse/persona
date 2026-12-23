package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// todoStateVersion names the rows a TodoStateRow is read from: the transaction that wrote each of the three and where it
// stands (xmin, ctid). Postgres never changes a row in place: every UPDATE, by whatever program, writes a new version of
// it, also one that sets what was there, and a rolled-back one leaves the old version as it was. A transaction number
// is used again only after the server went back in time. A server restored to an earlier moment has been started anew. One
// that recovered from a crash may have lost its last commits (with synchronous_commit off); its first process then goes
// on, but it starts the others anew, the checkpointer among them. So both starts are in the version. A role that may not
// see the server's own processes gets the first alone.
const todoStateVersion = `concat((SELECT extract(epoch FROM pg_postmaster_start_time())), ',',
	(SELECT extract(epoch FROM min(backend_start)) FROM pg_stat_activity WHERE backend_type = 'checkpointer'),
	';', t.xmin, t.ctid, ';', s.xmin, s.ctid, ';', r.xmin, r.ctid)`

// What a task's review ledger weighs is the time of reading a TodoStateRow: to take its last review Postgres unpacks all
// of them. So the condition stands with the ledger, behind the OFFSET that keeps the planner from moving it: an unchanged
// to-do's ledger is not touched.
var todoStateChanges = `SELECT t.id, v.version, k.id IS NULL, f.*
	FROM ` + todoStateTables + `
	CROSS JOIN LATERAL (SELECT ` + todoStateVersion + ` AS version) v
	LEFT JOIN unnest($2::text[], $3::text[]) AS k(id, version) ON k.id = t.id AND k.version = v.version
	LEFT JOIN LATERAL (SELECT ` + todoStateColumns + `
		FROM (SELECT s.reviews->-1 AS value WHERE k.id IS NULL OFFSET 0) last_review
		CROSS JOIN LATERAL (SELECT ` + todoStateBasis + ` AS value) basis) f ON true
	WHERE t.id = ANY($1)`

// ListTodoStateChanges is ListTodoStates for a caller that kept rows: known has the version each was read at, by id. It
// answers the rows of the to-dos that have changed since or are not in known, and the version of every one of ids that is
// there, all as of one moment (one statement). A to-do that waits for the owner's decision has no version ("") and must
// not be kept: its row is read from the open decisions as well.
func (d *DB) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (changed map[string]TodoStateRow, versions map[string]string, err error) {
	knownIDs, knownVersions := make([]string, 0, len(known)), make([]string, 0, len(known))
	for id, version := range known {
		knownIDs, knownVersions = append(knownIDs, id), append(knownVersions, version)
	}
	rows, err := d.pool.Query(ctx, todoStateChanges, ids, knownIDs, knownVersions)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	changed, versions = map[string]TodoStateRow{}, make(map[string]string, len(ids))
	for rows.Next() {
		var id, version string
		var isNew bool
		row, err := scanTodoState(afterColumns{rows, []any{&id, &version, &isNew}, &isNew})
		if err != nil {
			return nil, nil, err
		}
		if isNew {
			changed[id] = row
			if row.SupervisionState == "needs_user" {
				version = ""
			}
		}
		versions[id] = version
	}
	return changed, versions, rows.Err()
}

// afterColumns scans its own columns first and the rest of the row only while wanted says it is there.
type afterColumns struct {
	pgx.Rows
	first  []any
	wanted *bool
}

func (a afterColumns) Scan(dest ...any) error {
	skip := make([]any, len(a.first)+len(dest)) // a nil destination leaves its column alone
	copy(skip, a.first)
	if err := a.Rows.Scan(skip...); err != nil || !*a.wanted {
		return err
	}
	copy(skip[len(a.first):], dest)
	return a.Rows.Scan(skip...)
}
