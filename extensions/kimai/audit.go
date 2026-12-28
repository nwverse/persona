package main

import (
	"cmp"
	"context"
	"slices"
	"time"
)

const auditIDSample = 8

type auditEntry struct {
	id, start, stop, saved int64
	running, known         bool
}

type auditInterval struct {
	ID      int64     `json:"id"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Elapsed int64     `json:"elapsed_seconds"`
	Running bool      `json:"running"`
	Clipped bool      `json:"clipped"`
	Saved   *int64    `json:"saved_seconds,omitempty"`
	Delta   *int64    `json:"saved_minus_elapsed_seconds,omitempty"`
}

type auditTotals struct {
	Entries        int   `json:"entries"`
	Running        int   `json:"running"`
	Elapsed        int64 `json:"sum_elapsed_seconds"`
	Covered        int64 `json:"covered_seconds"`
	Concurrent     int64 `json:"overlap_seconds"`
	Excess         int64 `json:"excess_seconds"`
	Peak           int   `json:"peak_concurrent"`
	RunningSeconds int64 `json:"running_elapsed_seconds"`
}

type savedComparison struct {
	Compared  int   `json:"compared_entries"`
	Different int   `json:"different_entries"`
	Missing   int   `json:"missing_duration_entries"`
	Seconds   int64 `json:"saved_seconds"`
	Delta     int64 `json:"saved_minus_elapsed_seconds"`
}

type auditDay struct {
	Date   string      `json:"date"`
	Window int64       `json:"observed_seconds"`
	Totals auditTotals `json:"totals"`
}

type auditOverlap struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Seconds int64     `json:"seconds"`
	Count   int       `json:"concurrent"`
	IDs     []int64   `json:"entry_ids"`
	More    bool      `json:"more_ids,omitempty"`
}

type auditReport struct {
	From     string          `json:"from"`
	Through  string          `json:"through"`
	Zone     string          `json:"zone"`
	AsOf     time.Time       `json:"as_of"`
	Totals   auditTotals     `json:"totals"`
	Saved    savedComparison `json:"full_stopped_entries"`
	CarryIn  int             `json:"started_before_range"`
	Clipped  int             `json:"clipped_entries"`
	Days     []auditDay      `json:"days,omitempty"`
	Overlaps []auditOverlap  `json:"overlaps,omitempty"`
	Entries  []auditInterval `json:"entries,omitempty"`
}

func (r *auditReport) add(span auditSpan, e auditEntry) {
	stop := e.stop
	if e.running {
		stop = span.at.Unix()
	}
	lo, hi := max(e.start, span.begin), min(stop, span.end)
	if lo >= hi {
		return
	}
	entry := auditInterval{ID: e.id, Start: time.Unix(lo, 0).In(span.zone), End: time.Unix(hi, 0).In(span.zone),
		Running: e.running, Elapsed: hi - lo, Clipped: lo != e.start || hi != stop}
	if lo != e.start {
		r.CarryIn++
	}
	if e.running {
		r.Totals.Running++
	}
	if entry.Clipped {
		r.Clipped++
	} else if !e.running {
		if e.known {
			// Never apportion a stored break or rounding adjustment
			// between days or infer a duration for a partial interval.
			delta := e.saved - entry.Elapsed
			entry.Saved, entry.Delta = &e.saved, &delta
			r.Saved.Compared++
			r.Saved.Seconds += e.saved
			r.Saved.Delta += delta
			if delta != 0 {
				r.Saved.Different++
			}
		} else {
			r.Saved.Missing++
		}
	}
	r.Entries = append(r.Entries, entry)
}

type auditBoundary struct {
	stamp, id int64
	start     bool
}

func (r *auditReport) day(ctx context.Context, span auditSpan, date auditDate) error {
	stop := min(date.end, span.end)
	day := auditDay{Date: date.label, Window: max(0, stop-date.begin)}
	m := &day.Totals
	var edges []auditBoundary
	for _, entry := range r.Entries {
		lo, hi := max(date.begin, entry.Start.Unix()), min(stop, entry.End.Unix())
		if lo >= hi {
			continue
		}
		m.Entries++
		if entry.Running {
			m.Running++
			m.RunningSeconds += hi - lo
		}
		edges = append(edges, auditBoundary{lo, entry.ID, true}, auditBoundary{hi, entry.ID, false})
	}
	slices.SortFunc(edges, func(a, b auditBoundary) int { return cmp.Compare(a.stamp, b.stamp) })
	// Account for the segment before each group of equal timestamps.
	// An end that meets a start never makes either entry overlap.
	active := make([]int64, 0, m.Entries)
	last := date.begin
	for i, edge := range edges {
		if i%64 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		n, seconds := len(active), edge.stamp-last
		if n > 0 && seconds > 0 {
			m.Peak = max(m.Peak, n)
			m.Covered += seconds
			m.Elapsed += int64(n) * seconds
			if n > 1 {
				m.Concurrent += seconds
				fragment := auditOverlap{Start: time.Unix(last, 0).In(span.zone), End: time.Unix(edge.stamp, 0).In(span.zone),
					Seconds: seconds, Count: n, More: n > auditIDSample}
				fragment.IDs = slices.Clone(active[:min(n, auditIDSample)])
				r.Overlaps = append(r.Overlaps, fragment)
			}
		}
		pos, present := slices.BinarySearch(active, edge.id)
		if edge.start == present {
			return errAuditData
		}
		if edge.start {
			active = slices.Insert(active, pos, edge.id)
		} else {
			active = slices.Delete(active, pos, pos+1)
		}
		last = edge.stamp
	}
	m.Excess = m.Elapsed - m.Covered
	r.Totals.Elapsed += m.Elapsed
	r.Totals.Covered += m.Covered
	r.Totals.Concurrent += m.Concurrent
	r.Totals.Excess += m.Excess
	r.Totals.RunningSeconds += m.RunningSeconds
	r.Totals.Peak = max(r.Totals.Peak, m.Peak)
	r.Days = append(r.Days, day)
	return nil
}

func measureTime(ctx context.Context, span auditSpan, entries []auditEntry) (auditReport, error) {
	result := auditReport{From: span.from, Through: span.through, Zone: span.zone.String(), AsOf: span.at}
	for _, entry := range entries {
		result.add(span, entry)
	}
	slices.SortFunc(result.Entries, func(a, b auditInterval) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.ID, b.ID))
	})
	result.Totals.Entries = len(result.Entries)
	for _, date := range span.dates {
		if err := ctx.Err(); err != nil {
			return auditReport{}, err
		}
		if err := result.day(ctx, span, date); err != nil {
			return auditReport{}, err
		}
	}
	return result, nil
}
