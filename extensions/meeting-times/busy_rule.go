package main

import (
	"strconv"
	"strings"
	"time"
)

type busyRule struct {
	weekly      bool
	step, count int
	weekdays    [7]bool
	weekStart   time.Weekday
	until       *calendarPoint
}

func weekdayCode(s string) (time.Weekday, bool) {
	for i, code := range []string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"} {
		if s == code {
			return time.Weekday(i), true
		}
	}
	return 0, false
}

func ruleNumber(raw string, limit int) (int, error) {
	if len(raw) == 0 || len(raw) > 9 || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, errBusySeries
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, errBusySeries
	}
	if n > limit {
		return 0, errBusyLimit
	}
	return n, nil
}

func (r *busyReader) parseRule(p busyProperty, start calendarPoint) (busyRule, error) {
	var none busyRule
	if len(p.params) > 0 || p.value == "" || len(p.value) > 512 {
		return none, errBusySeries
	}
	rule := busyRule{step: 1, weekStart: time.Monday}
	seen := map[string]bool{}
	for part := range strings.SplitSeq(strings.ToUpper(p.value), ";") {
		name, value, ok := strings.Cut(part, "=")
		if !ok || value == "" || seen[name] {
			return none, errBusySeries
		}
		seen[name] = true
		switch name {
		case "FREQ":
			if value != "DAILY" && value != "WEEKLY" {
				return none, errBusySeries
			}
			rule.weekly = value == "WEEKLY"
		case "INTERVAL", "COUNT":
			limit := 366
			if name == "COUNT" {
				limit = 1000000
			}
			n, err := ruleNumber(value, limit)
			if err != nil {
				return none, err
			}
			if name == "COUNT" {
				rule.count = n
			} else {
				rule.step = n
			}
		case "WKST":
			day, valid := weekdayCode(value)
			if !valid {
				return none, errBusySeries
			}
			rule.weekStart = day
		case "BYDAY":
			for token := range strings.SplitSeq(value, ",") {
				day, valid := weekdayCode(token)
				if !valid || rule.weekdays[day] {
					return none, errBusySeries
				}
				rule.weekdays[day] = true
			}
		case "UNTIL":
			prop := busyProperty{value: value}
			if start.day {
				prop.params = map[string]string{"VALUE": "DATE"}
			}
			until, err := r.point(prop, !start.day && !start.floating)
			if err != nil || until.day != start.day || until.floating != start.floating || until.key().Before(start.key()) {
				return none, errBusySeries
			}
			rule.until = &until
		default:
			return none, errBusySeries
		}
	}
	if !seen["FREQ"] || seen["COUNT"] && seen["UNTIL"] || seen["WKST"] && !rule.weekly {
		return none, errBusySeries
	}
	if !seen["BYDAY"] {
		for i := range rule.weekdays {
			rule.weekdays[i] = !rule.weekly || time.Weekday(i) == start.wall.Weekday()
		}
	}
	// RFC 5545 leaves a rule out of sync with DTSTART undefined.
	if !rule.weekdays[start.wall.Weekday()] {
		return none, errBusySeries
	}
	return rule, nil
}

func (rule busyRule) occurs(first, wall time.Time) bool {
	if wall.Before(first) || !rule.weekdays[wall.Weekday()] {
		return false
	}
	// Both values are civil readings of the same time of day in a UTC
	// container. Unix subtraction avoids time.Duration's year limit.
	days := (wall.Unix() - first.Unix()) / 86400
	if rule.weekly {
		intoWeek := (int(first.Weekday()) - int(rule.weekStart) + 7) % 7
		return ((days+int64(intoWeek))/7)%int64(rule.step) == 0
	}
	return days%int64(rule.step) == 0
}

func (rule busyRule) afterEnd(point calendarPoint) bool {
	if rule.until == nil {
		return false
	}
	if point.day || point.floating {
		return point.wall.After(rule.until.wall)
	}
	return point.at.After(rule.until.at)
}

// A generated nonexistent wall time consumes no COUNT occurrence.
// A repeated wall reading uses the first instant. Explicit input times
// still go through the converter's normal ambiguity checks.
func generatedPoint(first calendarPoint, wall time.Time) (calendarPoint, int, error) {
	next := first
	next.wall = wall
	if first.day {
		return next, 1, nil
	}
	at, count, err := wallInstants(wall, first.loc)
	if err != nil {
		return calendarPoint{}, 0, err
	}
	if count == 0 {
		return calendarPoint{}, 0, nil
	}
	if at.Year() < 1 || at.Year() >= 9999 {
		return calendarPoint{}, 0, errBusyClock
	}
	next.at = at
	return next, count, nil
}
