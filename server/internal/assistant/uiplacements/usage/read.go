package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Position orders rows by identity, independently of changes to their totals.
type Position struct {
	Region w.UIPlacementRegionID `json:"region_id"`
	ID     w.UIPlacementID       `json:"id"`
}

type Total struct {
	Position
	Direct   int64 `json:"direct"`
	Overflow int64 `json:"overflow"`
}

type Query struct {
	Owner  w.UIPlacementOwnerKind `json:"owner"`
	Scope  w.UIPlacementScope     `json:"scope"`
	Window string                 `json:"window,omitempty"`
	Region w.UIPlacementRegionID  `json:"region_id,omitempty"`
	After  *Position              `json:"after,omitempty"`
}

type Report struct {
	Owner        w.UIPlacementOwnerKind `json:"owner"`
	Scope        w.UIPlacementScope     `json:"scope"`
	Enabled      bool                   `json:"enabled"`
	FirstDay     string                 `json:"first_day_utc"`
	LastDay      string                 `json:"last_day_utc"`
	ObservedOnly bool                   `json:"observed_only"`
	Rows         []Total                `json:"rows"`
	Next         *Position              `json:"next,omitempty"`
}

const PageSize = 32

const dailyTotals = `
SELECT region_id,entry_id,sum(uses_direct)::bigint,sum(uses_overflow)::bigint
FROM ui_placement_usage_daily
WHERE ` + predicate + ` AND day BETWEEN $4::date AND $5::date AND scope=$6
    AND ($7::text='' OR region_id=$7)
    AND (region_id COLLATE "C",entry_id COLLATE "C") > ($8::text,$9::text)
GROUP BY region_id,entry_id
ORDER BY region_id COLLATE "C",entry_id COLLATE "C"`

// Read returns only observed current catalog entries. Absence cannot prove non-use.
// A shared lock keeps a concurrent clear or disable ordered with this read.
func Read(ctx context.Context, db Database, owner w.UIPlacementOwnerRef, q Query, allowed map[w.UIPlacementTarget]bool, now time.Time) (Report, error) {
	days := 30
	if q.Window == "7d" {
		days = 7
	}
	now = now.UTC()
	first := now.AddDate(0, 0, 1-days)
	result := Report{Owner: owner.Kind, Scope: q.Scope, Enabled: true, FirstDay: first.Format(time.DateOnly), LastDay: now.Format(time.DateOnly), ObservedOnly: true, Rows: []Total{}}
	var after Position
	if q.After != nil {
		after = *q.After
	}
	err := db.Transaction(ctx, func(tx pgx.Tx) error {
		args := ownerArgs(owner)
		err := tx.QueryRow(ctx, "SELECT enabled FROM ui_placement_usage_control WHERE "+predicate+" FOR SHARE", args...).Scan(&result.Enabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || !result.Enabled {
			return err
		}
		args = append(args, first, now, q.Scope.String(), q.Region.String(), after.Region.String(), after.ID.String())
		rows, err := tx.Query(ctx, dailyTotals, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t Total
			if err := rows.Scan(&t.Region, &t.ID, &t.Direct, &t.Overflow); err != nil {
				return err
			}
			if !allowed[w.UIPlacementTarget{Scope: q.Scope, RegionID: t.Region, ID: t.ID}] {
				continue
			}
			if len(result.Rows) == PageSize {
				last := result.Rows[PageSize-1].Position
				result.Next = &last
				break
			}
			result.Rows = append(result.Rows, t)
		}
		return rows.Err()
	})
	return result, err
}
