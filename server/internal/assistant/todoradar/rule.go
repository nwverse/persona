// Package todoradar holds the deterministic selection rules shared by the
// Assistant's stale to-do radar. It has no store or service dependencies.
//
//persona:layer library
package todoradar

import (
	"strings"
	"time"
)

const (
	// DefaultUnstartedAfter catches an item much earlier than the generic
	// 24-hour no-next-step sweep when it has no deadline at all.
	DefaultUnstartedAfter = 6 * time.Hour
	minThresholdMinutes   = 1
	maxThresholdMinutes   = 7 * 24 * 60
)

// ValidMinutes reports whether a persisted threshold is within the supported range.
func ValidMinutes(n int) bool {
	return n >= minThresholdMinutes && n <= maxThresholdMinutes
}

// EarlyThreshold resolves the optional unstarted/no-due threshold. Invalid or
// missing values use six hours; the master stale switch still disables all scans.
func EarlyThreshold(configured *int) time.Duration {
	if configured == nil || !ValidMinutes(*configured) {
		return DefaultUnstartedAfter
	}
	return time.Duration(*configured) * time.Minute
}

// RawLadder applies each persisted minutes pointer independently. Validation
// and ordering are checked afterwards by ValidLadder, so an invalid combination
// falls back together rather than preserving a nonsensical partial ladder.
func RawLadder(supervisor, brief, owner *int, defSupervisor, defBrief, defOwner time.Duration) (time.Duration, time.Duration, time.Duration) {
	s, b, o := defSupervisor, defBrief, defOwner
	if supervisor != nil {
		s = time.Duration(*supervisor) * time.Minute
	}
	if brief != nil {
		b = time.Duration(*brief) * time.Minute
	}
	if owner != nil {
		o = time.Duration(*owner) * time.Minute
	}
	return s, b, o
}

// ValidLadder validates the generic supervisor/brief/owner threshold ordering.
func ValidLadder(supervisor, brief, owner time.Duration) bool {
	return ValidMinutes(int(supervisor/time.Minute)) &&
		ValidMinutes(int(brief/time.Minute)) &&
		ValidMinutes(int(owner/time.Minute)) &&
		supervisor <= brief && brief <= owner
}

// CandidateThreshold lowers the age bar only for an unstarted item with no
// deadline. A due moment or due date keeps the generic threshold, so adding a
// deadline is also what lets the pending early signal revalidate away.
func CandidateThreshold(generic, early time.Duration, dueAt *time.Time, dueDate string) time.Duration {
	if dueAt == nil && strings.TrimSpace(dueDate) == "" && early > 0 && early < generic {
		return early
	}
	return generic
}

// EarlyMinutes applies the narrower unstarted/no-due rule. blockReason is the
// existing deterministic exclusion result: any non-empty value means a legal
// wait, active Agent, review/park state, dependency, reminder, responsible
// party, runtime wait or other owned next step. The caller supplies the same
// stagnation baseline used by the generic sweep.
func EarlyMinutes(now, since time.Time, dueAt *time.Time, dueDate, blockReason string, threshold time.Duration) (int, bool) {
	if blockReason != "" || dueAt != nil || strings.TrimSpace(dueDate) != "" || since.IsZero() {
		return 0, false
	}
	if threshold <= 0 {
		threshold = DefaultUnstartedAfter
	}
	age := now.Sub(since)
	if age < threshold {
		return 0, false
	}
	return int(age / time.Minute), true
}

// PhaseKey names one stagnation phase. It intentionally matches the generic
// stale-key format so the early and 24-hour rules share one durable fingerprint
// instead of notifying twice when the item crosses the later threshold.
func PhaseKey(since time.Time) string {
	return "unplanned@" + since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// WithOwnership adds safe routing facts to a supervisor entry. Empty values
// are omitted; the caller resolves a direction label and current supervisor.
func WithOwnership(detail, direction, supervisor string) string {
	parts := make([]string, 0, 2)
	if direction = strings.TrimSpace(direction); direction != "" {
		parts = append(parts, "direction="+clip(direction, 160))
	}
	if supervisor = strings.TrimSpace(supervisor); supervisor != "" {
		parts = append(parts, "supervisor="+clip(supervisor, 160))
	}
	if len(parts) == 0 {
		return detail
	}
	return strings.TrimSpace(detail + "; " + strings.Join(parts, "; "))
}

func clip(raw string, limit int) string {
	raw = strings.Join(strings.Fields(raw), " ")
	if len(raw) <= limit {
		return raw
	}
	return raw[:limit]
}
