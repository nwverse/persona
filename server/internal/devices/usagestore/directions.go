package usagestore

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// UsageDirectionSpan includes the original counts so legacy usage can be
// reconciled without assigning a directory to a direction.
type UsageDirectionSpan = devicewire.UsageDirectionSpan

// UsageDirectionSpans reads all retention tiers in one snapshot, grouping
// machines and projects together without normalizing transcript model IDs.
func (s *Store) UsageDirectionSpans(ctx context.Context, from, to time.Time) ([]UsageDirectionSpan, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT model, launcher, agent,
			sum(input)::bigint, sum(cache_write)::bigint, sum(cache_read)::bigint, sum(output)::bigint, sum(requests)::bigint,
			usage_direction_sum(array_agg(directions) FILTER (WHERE directions IS NOT NULL))
		FROM machine_usage WHERE ts >= $1 AND ts < $2
		GROUP BY model, launcher, agent`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageDirectionSpan
	for rows.Next() {
		var sp UsageDirectionSpan
		t := &sp.Total
		if err := rows.Scan(&sp.Model, &sp.Launcher, &sp.Agent, &t.Input, &t.CacheWrite, &t.CacheRead, &t.Output, &t.Requests, &sp.Parts); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}
