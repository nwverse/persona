package main

import (
	"errors"
	"strings"
	"time"
	_ "time/tzdata"
)

const maxAuditDays = 31

var (
	errAuditRange   = errors.New("Choose one to 31 consecutive Kimai account dates ending today or earlier.")
	errAuditData    = errors.New("Kimai returned incomplete or inconsistent time records. Refresh the review.")
	errAuditLimit   = errors.New("Too many time entries for one review. Choose a shorter date range.")
	errAuditChanged = errors.New("The time entries, account or review options changed. Start a new review.")
)

type auditDate struct {
	label      string
	begin, end int64
}

type auditSpan struct {
	zone                 *time.Location
	from, through, upper string
	at                   time.Time
	begin, end           int64
	dates                []auditDate
}

const auditLocalFormat = "2006-01-02T15:04:05"

// For a fixed offset, converting a whole day to an absolute interval is
// a translation. Intersect it with the zone's actual offset interval.
// This also handles midnight transitions and non-hour offset changes.
func accountDay(date time.Time, zone *time.Location) (auditDate, error) {
	d := auditDate{label: date.Format(time.DateOnly)}
	wall := date.Unix()
	start, limit := wall-30*3600, wall+54*3600
	found := false
	for i := 0; start < limit; i++ {
		if i >= 12 {
			return auditDate{}, errAuditRange
		}
		local := time.Unix(start, 0).In(zone)
		_, offset := local.Zone()
		_, until := local.ZoneBounds()
		stop := limit
		if !until.IsZero() {
			stop = min(stop, until.Unix())
		}
		if stop <= start {
			return auditDate{}, errAuditRange
		}
		first := max(start, wall-int64(offset))
		last := min(stop, wall+86400-int64(offset))
		if first < last {
			if found && first != d.end {
				return auditDate{}, errAuditRange
			}
			if !found {
				d.begin = first
			}
			d.end = last
			found = true
		}
		start = stop
	}
	if !found {
		return auditDate{}, errAuditRange
	}
	return d, nil
}

func newAuditSpan(zone, from, through string, now time.Time) (auditSpan, error) {
	if zone == "" || zone == "Local" || len(zone) > 96 || strings.HasPrefix(zone, "right/") || strings.HasPrefix(zone, "posix/") {
		return auditSpan{}, errAuditData
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return auditSpan{}, errAuditData
	}
	first, err := time.Parse(time.DateOnly, from)
	if err != nil || first.Year() < 1 {
		return auditSpan{}, errAuditRange
	}
	last, err := time.Parse(time.DateOnly, through)
	if err != nil || last.Before(first) || !last.Before(first.AddDate(0, 0, maxAuditDays)) || through > now.In(loc).Format(time.DateOnly) {
		return auditSpan{}, errAuditRange
	}
	span := auditSpan{zone: loc, from: from, through: through, at: now.UTC().Truncate(time.Second)}
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		part, err := accountDay(day, loc)
		if err != nil {
			return auditSpan{}, err
		}
		if len(span.dates) == 0 {
			span.begin = part.begin
		} else if span.end != part.begin {
			return auditSpan{}, errAuditRange
		}
		span.end = part.end
		span.dates = append(span.dates, part)
	}
	// Kimai's inclusive end filter applies to start times. Query up to
	// the next date boundary and clip locally, including for running time.
	span.upper = time.Unix(span.end, 0).In(loc).Format(auditLocalFormat)
	span.end = min(span.end, span.at.Unix())
	return span, nil
}
