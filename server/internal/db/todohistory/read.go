package todohistory

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

type reader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Read joins both halves in one statement snapshot. A concurrent archival
// cannot cause either a gap or a duplicate at the in-memory tail boundary.
// No cursor means the caller's existing projection remains authoritative.
func Read(ctx context.Context, db reader, kind, id string) ([]byte, error) {
	parent := `SELECT history_cursor, reviews AS hot FROM todo_supervision WHERE todo_id=$1`
	if kind == Brief {
		parent = `SELECT history_cursor,state->'log' AS hot FROM task_briefs WHERE id=$1`
	}
	var meta, raw, archive []byte
	var valid bool
	err := db.QueryRow(ctx, `WITH parent AS (`+parent+`)
  SELECT history_cursor, hot, a.items, coalesce(a.valid,false)
  FROM parent CROSS JOIN LATERAL (
   SELECT jsonb_agg(jsonb_build_object('position',position,'payload',payload) ORDER BY position) AS items,
    bool_and(digest=sha256(convert_to(payload::text,'UTF8')) AND version <= (convert_from(history_cursor,'UTF8')::jsonb->>'version')::bigint) AS valid
   FROM todo_history_segments WHERE kind=$2 AND entity_id=$1
  ) a WHERE history_cursor IS NOT NULL`, id, kind).Scan(&meta, &raw, &archive, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !valid {
		return nil, corrupt
	}
	c, err := parseCursor(meta)
	if err != nil {
		return nil, err
	}
	hot, err := decode(raw)
	if err != nil {
		return nil, err
	}
	if err := c.checkHot(hot); err != nil {
		return nil, err
	}
	var cold []segment
	if json.Unmarshal(archive, &cold) != nil || int64(len(cold)) != c.Count || len(hot) < len(c.Positions) {
		return nil, corrupt
	}
	all := make([]json.RawMessage, 0, len(hot)+len(cold))
	i := 0
	for _, item := range cold {
		if item.Position <= 0 || item.Position > c.Next {
			return nil, corrupt
		}
		for i < len(c.Positions) && c.Positions[i] < item.Position {
			all = append(all, hot[i])
			i++
		}
		if i < len(c.Positions) && c.Positions[i] == item.Position {
			if !slices.Contains(c.Previews, item.Position) {
				return nil, corrupt
			}
			i++
		}
		all = append(all, item.Payload)
	}
	return json.Marshal(append(all, hot[i:]...))
}
