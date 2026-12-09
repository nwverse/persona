package taskapp

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	ParkDefault = 24 * time.Hour
	ParkMin     = time.Minute
	ParkMax     = 30 * 24 * time.Hour
	parkedState = "parked"
)

// RestoreParkAfterSideTurn restores the park ended by this stretch and stamps its original review.
// A repeated judgment still clears the side-turn check without rewriting the ledger.
func RestoreParkAfterSideTurn(state *string, until, work, now time.Time, endedAt, restoredAt *time.Time, blocked bool) (changed, absorb bool) {
	if blocked || !now.Before(until) {
		return false, false
	}
	switch *state {
	case parkedState:
		return false, endedAt.IsZero() && !restoredAt.IsZero() && !restoredAt.Before(work)
	case "", "rework":
		if endedAt.IsZero() || endedAt.Before(work) {
			return false, false
		}
		*state, *endedAt, *restoredAt = parkedState, time.Time{}, now.UTC()
		return true, true
	default:
		return false, false
	}
}

// ParkReminderDue reports when the first reminder or its next retry can be raised.
func ParkReminderDue(at, until, lastReminder time.Time, resends, maxResends int, retryAfter time.Duration, now time.Time) (string, bool) {
	if now.Before(until) || !lastReminder.IsZero() && (resends >= maxResends || now.Before(laterParkTime(lastReminder, until).Add(retryAfter))) {
		return "", false
	}
	return ParkReminderKey(at, lastReminder, resends), true
}

func laterParkTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ParkReminderKey identifies the first reminder or a numbered retry for the same review.
func ParkReminderKey(at, lastReminder time.Time, resends int) string {
	key := "parked@" + at.UTC().Format(time.RFC3339Nano)
	if lastReminder.IsZero() {
		return key
	}
	return key + "#resend=" + strconv.Itoa(resends+1)
}

// ParseParkUntil reads a park's time: a duration ("3d", "36h", "2d12h", "90m") or an RFC 3339 time; "" is ParkDefault
// from now. It must be ParkMin to ParkMax ahead.
func ParseParkUntil(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return now.Add(ParkDefault).UTC(), nil
	}
	var at time.Time
	if d, ok := parkDuration(raw); ok {
		at = now.Add(d)
	} else if t, err := time.Parse(time.RFC3339, raw); err == nil {
		at = t
	} else {
		return time.Time{}, fmt.Errorf("until %q: give a duration such as 3d, 36h or 90m, or an RFC 3339 time", raw)
	}
	if d := at.Sub(now); d < ParkMin || d > ParkMax {
		return time.Time{}, fmt.Errorf("until %q: must be between 1 minute and 30 days from now", raw)
	}
	return at.UTC(), nil
}

// parkDuration reads a duration that may count days ("3d", "2d12h"), which time.ParseDuration does not.
func parkDuration(raw string) (time.Duration, bool) {
	days, rest, hasDays := strings.Cut(raw, "d")
	if !hasDays {
		d, err := time.ParseDuration(raw)
		return d, err == nil
	}
	n, err := strconv.Atoi(days)
	if err != nil || n < 0 || n > 365 {
		return 0, false
	}
	d := time.Duration(n) * 24 * time.Hour
	if rest != "" {
		more, err := time.ParseDuration(rest)
		if err != nil || more < 0 {
			return 0, false
		}
		d += more
	}
	return d, true
}
