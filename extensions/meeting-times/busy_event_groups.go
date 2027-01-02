package main

import (
	"context"
	"strings"
	"time"
)

type recurrenceStats struct {
	Series         int `json:"series"`
	InWindow       int `json:"busy_occurrences_in_window"`
	Additional     int `json:"additional_dates"`
	Exclusions     int `json:"exclusion_dates"`
	Replacements   int `json:"replacement_events"`
	Removed        int `json:"cancelled_or_transparent_instances"`
	SkippedClocks  int `json:"skipped_generated_clocks"`
	RepeatedClocks int `json:"repeated_generated_clocks"`
}

type recurrenceBudget struct {
	days, dates, starts int
}

func newRecurrenceBudget() *recurrenceBudget {
	return &recurrenceBudget{days: 65536, dates: 512, starts: 4096}
}

func (c *busyComponent) acceptRecurring(p busyProperty) error {
	switch p.key {
	case "RRULE", "RECURRENCE-ID":
		if p.value == "" || c.fields[p.key].key != "" {
			return errBusySeries
		}
		c.fields[p.key] = p
	case "RDATE":
		c.additional = append(c.additional, p)
	case "EXDATE":
		c.excluded = append(c.excluded, p)
	default:
		return c.accept(p)
	}
	return nil
}

func (c busyComponent) hasRecurrence() bool {
	return c.fields["RRULE"].key != "" || len(c.additional) > 0 || len(c.excluded) > 0
}

type eventGroup struct {
	master  busyComponent
	changes []busyComponent
}

// Detached exceptions can precede their parent, and a moved exception
// can cross the edge of the requested calendar window. Group first.
// Component IDs never reach the result or an error string.
func (r *busyReader) expandEvents(ctx context.Context, events []busyComponent, otherIDs map[string]bool) error {
	groups := map[string]*eventGroup{}
	var ordered []*eventGroup
	for _, event := range events {
		if err := ctx.Err(); err != nil {
			return err
		}
		uid := event.fields["UID"]
		detached := event.fields["RECURRENCE-ID"].key != ""
		if uid.value == "" {
			if detached || event.hasRecurrence() {
				return errBusySeries
			}
			if err := r.event(event); err != nil {
				return err
			}
			continue
		}
		if otherIDs[uid.value] || len(uid.value) > 512 || strings.TrimSpace(uid.value) != uid.value ||
			len(uid.params) > 0 && (len(uid.params) != 1 || !strings.EqualFold(uid.params["VALUE"], "TEXT")) {
			return errBusySeries
		}
		group := groups[uid.value]
		if group == nil {
			group = &eventGroup{}
			groups[uid.value] = group
			ordered = append(ordered, group)
		}
		if detached {
			if event.hasRecurrence() {
				return errBusySeries
			}
			group.changes = append(group.changes, event)
		} else {
			if group.master.fields != nil {
				return errBusySeries
			}
			group.master = event
		}
	}
	for _, group := range ordered {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case group.master.fields == nil:
			return errBusySeries
		case !group.master.hasRecurrence():
			if len(group.changes) > 0 {
				return errBusySeries
			}
			if err := r.event(group.master); err != nil {
				return err
			}
		default:
			if err := r.expandGroup(ctx, *group); err != nil {
				return err
			}
		}
	}
	return nil
}

type recurringChange struct {
	original    calendarPoint
	replacement *eventExtent
}

type recurringEvent struct {
	base         eventExtent
	rule         *busyRule
	starts       map[time.Time]calendarPoint
	excluded     map[time.Time]bool
	changes      map[time.Time]recurringChange
	lower, upper time.Time
}

func (r *busyReader) recurrencePoint(p busyProperty, master calendarPoint) (calendarPoint, error) {
	if r.expansion.dates <= 0 {
		return calendarPoint{}, errBusyLimit
	}
	r.expansion.dates--
	point, err := r.point(p, false)
	if err != nil {
		return calendarPoint{}, err
	}
	if point.day != master.day || point.floating != master.floating {
		return calendarPoint{}, errBusySeries
	}
	if !point.day && !point.floating {
		// Match absolute instants, then restore the master's wall frame
		// for weekday checks and calendar-day durations.
		local := point.at.In(master.loc)
		point.wall = time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(), 0, time.UTC)
		point.loc = master.loc
	}
	return point, nil
}

func (s *recurringEvent) dates(r *busyReader, list []busyProperty) error {
	for _, prop := range list {
		for value := range strings.SplitSeq(prop.value, ",") {
			item := prop
			item.value = value
			point, err := r.recurrencePoint(item, s.base.start)
			if err != nil {
				return err
			}
			if prop.key == "EXDATE" {
				if !s.excluded[point.key()] {
					r.result.Expansions.Exclusions++
				}
				s.excluded[point.key()] = true
			} else {
				r.result.Expansions.Additional++
				if err := s.add(r, point); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *recurringEvent) exceptions(r *busyReader, changes []busyComponent) error {
	for _, component := range changes {
		point, err := r.recurrencePoint(component.fields["RECURRENCE-ID"], s.base.start)
		if err != nil {
			return err
		}
		key := point.key()
		if _, duplicate := s.changes[key]; duplicate || s.excluded[key] {
			return errBusySeries
		}
		change := recurringChange{original: point}
		keep, err := r.disposition(component)
		if err != nil {
			return err
		}
		if keep {
			replacement, err := r.extent(component)
			if err != nil {
				return err
			}
			if replacement.start.day != s.base.start.day || replacement.instant && !s.base.instant {
				return errBusySeries
			}
			change.replacement = &replacement
			r.result.Expansions.Replacements++
		} else {
			r.result.Expansions.Removed++
		}
		s.changes[key] = change
	}
	return nil
}
