package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// How far the information tagging of each assistant conversation got (migrations/manager/
// 20261216171915_assistant_info_tag_turns.sql): the transcript seq it covered through, and whether turns wait.

// InfoTagTurns is one conversation's row.
type InfoTagTurns struct {
	SessionID string
	MachineID string
	// Through is the last transcript seq a tagging covered; 0 when none is known.
	Through int
	// Ends is the number of turn ends counted.
	Ends int64
	// PendingSince is when the oldest turn no tagging covered yet ended; zero when none waits.
	PendingSince time.Time
}

// InfoTagTurnEnded counts a turn end of conversation sid on machine, at at: the conversation waits to be tagged from
// then on, unless an older turn already makes it wait.
func (d *DB) InfoTagTurnEnded(ctx context.Context, sid, machine string, at time.Time) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO assistant_info_tag_turns AS t (session_id, machine_id, turn_ends, pending_since)
		VALUES ($1, $2, 1, $3)
		ON CONFLICT (session_id) DO UPDATE SET
			machine_id = CASE WHEN EXCLUDED.machine_id <> '' THEN EXCLUDED.machine_id ELSE t.machine_id END,
			turn_ends = t.turn_ends + 1, pending_since = COALESCE(t.pending_since, EXCLUDED.pending_since), updated_at = now()`,
		sid, machine, at)
	return err
}

// InfoTagTurnsOf is conversation sid's row; false when it has none.
func (d *DB) InfoTagTurnsOf(ctx context.Context, sid string) (InfoTagTurns, bool, error) {
	row := InfoTagTurns{SessionID: sid}
	var through int64
	var since *time.Time
	err := d.pool.QueryRow(ctx, `SELECT machine_id, through_seq, turn_ends, pending_since FROM assistant_info_tag_turns
		WHERE session_id = $1`, sid).Scan(&row.MachineID, &through, &row.Ends, &since)
	if errors.Is(err, pgx.ErrNoRows) {
		return InfoTagTurns{}, false, nil
	}
	if err != nil {
		return InfoTagTurns{}, false, err
	}
	row.Through = int(through)
	if since != nil {
		row.PendingSince = *since
	}
	return row, true, nil
}

// InfoTagCovered records that a tagging of conversation sid covered its transcript through seq (the row never goes
// back). With settled, the tagging covered every turn it was started for: nothing waits any more, unless a turn ended
// after it read them (the turn ends counted are no longer ends).
func (d *DB) InfoTagCovered(ctx context.Context, sid string, through int, ends int64, settled bool) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO assistant_info_tag_turns AS t (session_id, through_seq) VALUES ($1, $2)
		ON CONFLICT (session_id) DO UPDATE SET through_seq = GREATEST(t.through_seq, EXCLUDED.through_seq),
			pending_since = CASE WHEN $4 AND t.turn_ends = $3 THEN NULL ELSE t.pending_since END, updated_at = now()`,
		sid, int64(max(through, 0)), ends, settled)
	return err
}

// InfoTagPending is the conversations with turns waiting to be tagged, the longest waiting first, at most limit.
func (d *DB) InfoTagPending(ctx context.Context, limit int) ([]InfoTagTurns, error) {
	rows, err := d.pool.Query(ctx, `SELECT session_id, machine_id, through_seq, turn_ends, pending_since
		FROM assistant_info_tag_turns WHERE pending_since IS NOT NULL ORDER BY pending_since, session_id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InfoTagTurns
	for rows.Next() {
		var r InfoTagTurns
		var through int64
		if err := rows.Scan(&r.SessionID, &r.MachineID, &through, &r.Ends, &r.PendingSince); err != nil {
			return nil, err
		}
		r.Through = int(through)
		out = append(out, r)
	}
	return out, rows.Err()
}
