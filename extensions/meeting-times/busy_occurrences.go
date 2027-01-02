package main

import (
	"context"
	"slices"
	"time"
)

// Recurring spans are bounded independently of the age of the series.
// A source clock and a selected calendar date can be on opposite sides
// of the date line. Include a small civil margin for both zone offsets
// and nominal day lengths, then clip against the exact selected spans.
func (r *busyReader) newRecurringEvent(base eventExtent) (recurringEvent, error) {
	s := recurringEvent{
		base: base, starts: map[time.Time]calendarPoint{},
		excluded: map[time.Time]bool{}, changes: map[time.Time]recurringChange{},
	}
	first := r.dates[0].civil
	limit := r.dates[len(r.dates)-1].civil.AddDate(0, 0, 1)
	var seconds int64
	if !base.instant {
		seconds = base.end.Unix() - base.start.key().Unix()
		if seconds <= 0 {
			return recurringEvent{}, errBusyFormat
		}
		if base.nominal == "" && seconds > 366*86400 {
			return recurringEvent{}, errBusyLimit
		}
	}
	days := int((seconds + 86399) / 86400)
	if base.start.day {
		s.lower = first.AddDate(0, 0, 1-days)
		s.upper = limit
	} else {
		s.lower = first.AddDate(0, 0, -days-5)
		s.upper = limit.AddDate(0, 0, 3)
	}
	return s, nil
}

func (s *recurringEvent) near(wall time.Time) bool {
	return !wall.Before(s.lower) && wall.Before(s.upper)
}

func (s *recurringEvent) add(r *busyReader, point calendarPoint) error {
	key := point.key()
	if _, changed := s.changes[key]; !changed && !s.near(point.wall) {
		return nil
	}
	if _, exists := s.starts[key]; exists {
		return nil
	}
	if r.expansion.starts <= 0 {
		return errBusyLimit
	}
	r.expansion.starts--
	s.starts[key] = point
	return nil
}

// Match a detached instance outside the active scan directly for an
// uncounted rule. COUNT needs an ordinal, so its scan starts at DTSTART.
func (s *recurringEvent) outsideChange(r *busyReader, change recurringChange) error {
	original := change.original
	first := s.base.start
	if s.near(original.wall) || !s.rule.occurs(first.wall, original.wall) ||
		(original.wall.Unix()-first.wall.Unix())%86400 != 0 {
		return nil
	}
	point, count, err := generatedPoint(first, original.wall)
	if err != nil {
		return err
	}
	if count == 0 || point.key() != original.key() || s.rule.afterEnd(point) {
		return nil
	}
	return s.add(r, point)
}

func (s *recurringEvent) generate(ctx context.Context, r *busyReader) error {
	first := s.base.start
	if err := s.add(r, first); err != nil {
		return err
	}
	if s.rule == nil {
		return nil
	}
	rule := *s.rule
	begin, limit := first.wall, s.upper
	if rule.count == 0 {
		// Skip whole years without allocating or visiting each day.
		if begin.Before(s.lower) {
			y, m, d := s.lower.Date()
			begin = time.Date(y, m, d, first.wall.Hour(), first.wall.Minute(), first.wall.Second(), 0, time.UTC)
		}
		for _, change := range s.changes {
			if err := s.outsideChange(r, change); err != nil {
				return err
			}
		}
	} else {
		for _, change := range s.changes {
			if !change.original.wall.Before(limit) {
				limit = change.original.wall.AddDate(0, 0, 1)
			}
		}
	}
	if rule.until != nil {
		latest := rule.until.wall.AddDate(0, 0, 3)
		if latest.Before(limit) {
			limit = latest
		}
	}
	seen := 0
	for wall := begin; wall.Before(limit) && wall.Year() < 9999; wall = wall.AddDate(0, 0, 1) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.expansion.days <= 0 {
			return errBusyLimit
		}
		r.expansion.days--
		if !rule.occurs(first.wall, wall) {
			continue
		}
		point, count, err := generatedPoint(first, wall)
		if err != nil {
			return err
		}
		if count == 0 {
			if rule.until == nil || !wall.After(rule.until.wall) {
				r.result.Expansions.SkippedClocks++
			}
			continue
		}
		if rule.afterEnd(point) {
			break
		}
		if count > 1 {
			r.result.Expansions.RepeatedClocks++
		}
		seen++
		if err := s.add(r, point); err != nil {
			return err
		}
		if rule.count > 0 && seen == rule.count {
			break
		}
	}
	return nil
}

func (s *recurringEvent) shifted(start calendarPoint) (eventExtent, error) {
	instance := s.base
	instance.start = start
	if instance.instant {
		return instance, nil
	}
	if instance.nominal != "" {
		end, err := durationEnd(start, instance.nominal)
		if err != nil {
			return eventExtent{}, err
		}
		instance.end = end
	} else {
		// The master span was already bounded. A timed DTEND describes
		// elapsed duration, even when another date crosses a clock change.
		length := s.base.end.Sub(s.base.start.key())
		instance.end = start.key().Add(length)
	}
	if !instance.end.After(start.key()) || instance.end.Year() >= 9999 {
		return eventExtent{}, errBusyClock
	}
	return instance, nil
}

func (s *recurringEvent) include(ctx context.Context, r *busyReader) error {
	for key := range s.changes {
		if _, ok := s.starts[key]; !ok {
			return errBusySeries
		}
	}
	keys := make([]time.Time, 0, len(s.starts))
	for key := range s.starts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, time.Time.Compare)
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.excluded[key] {
			continue
		}
		var event eventExtent
		if changed, ok := s.changes[key]; ok {
			if changed.replacement == nil {
				continue
			}
			event = *changed.replacement
		} else {
			shifted, err := s.shifted(s.starts[key])
			if err != nil {
				return err
			}
			event = shifted
		}
		previous := len(r.busy)
		if err := r.includeEvent(event); err != nil {
			return err
		}
		if len(r.busy) > previous {
			r.result.Expansions.InWindow++
		}
	}
	return nil
}

func (r *busyReader) expandGroup(ctx context.Context, group eventGroup) error {
	master := group.master
	rule, hasRule := master.fields["RRULE"]
	if !hasRule && len(master.additional) == 0 {
		return errBusySeries
	}
	keep, err := r.disposition(master)
	if err != nil {
		return err
	}
	base, err := r.extent(master)
	if err != nil {
		return err
	}
	event, err := r.newRecurringEvent(base)
	if err != nil {
		return err
	}
	if hasRule {
		parsed, err := r.parseRule(rule, base.start)
		if err != nil {
			return err
		}
		event.rule = &parsed
	}
	r.result.Expansions.Series++
	if err := event.dates(r, master.excluded); err != nil {
		return err
	}
	if !keep && len(group.changes) > 0 {
		return errBusySeries
	}
	if err := event.exceptions(r, group.changes); err != nil {
		return err
	}
	if err := event.dates(r, master.additional); err != nil {
		return err
	}
	if !keep {
		return nil
	}
	if err := event.generate(ctx, r); err != nil {
		return err
	}
	return event.include(ctx, r)
}
