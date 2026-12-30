// Package monitorwake reads the existing timer and recurring schedule metadata of a background Monitor.
//
//persona:layer library
package monitorwake

import (
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	timerDesc = lazyre.New(`(?i)^Timer:\s*((?:\d+(?:\.\d+)?[hms]\s*)+)(?:,|$)`)
	timerUnit = lazyre.New(`(?i)(\d+(?:\.\d+)?)([hms])`)
)

// At returns the Monitor's declared wake time, or zero if it is unknown. A recurring
// wake is measured from observed activity so a missed tick does not roll forward.
func At(task proto.BackgroundTask, after time.Time, loc *time.Location) (wake time.Time, recurring bool) {
	if task.Kind != proto.BackgroundTaskKindMonitor {
		return time.Time{}, false
	}
	if task.ExpiresAt != nil {
		return *task.ExpiresAt, false
	}
	if !task.StartedAt.IsZero() {
		if duration := TimerDuration(task.Description); duration > 0 {
			return task.StartedAt.Add(duration), false
		}
	}
	if !after.IsZero() {
		if rule := Cron(task.Description); !rule.IsZero() {
			return rule.Next(after, loc), true
		}
	}
	return time.Time{}, false
}

// TimerDuration reads a legacy "Timer: 1h 2m 3s" Monitor description.
func TimerDuration(description string) time.Duration {
	m := timerDesc.FindStringSubmatch(strings.TrimSpace(description))
	if m == nil {
		return 0
	}
	var totalSec float64
	for _, unit := range timerUnit.FindAllStringSubmatch(m[1], -1) {
		n, err := strconv.ParseFloat(unit[1], 64)
		if err != nil || n <= 0 {
			continue
		}
		switch strings.ToLower(unit[2]) {
		case "h":
			totalSec += n * 3600
		case "m":
			totalSec += n * 60
		default:
			totalSec += n
		}
	}
	if totalSec > 0 && totalSec < 1e9 {
		return time.Duration(totalSec * float64(time.Second))
	}
	return 0
}

// Cron parses the cadence at the start of a "Cron:" description.
func Cron(description string) cronrule.Rule {
	const prefix = "Cron:"
	trimmed := strings.TrimSpace(description)
	if len(trimmed) < len(prefix) || !strings.EqualFold(trimmed[:len(prefix)], prefix) {
		return cronrule.Rule{}
	}
	fields := strings.Fields(trimmed[len(prefix):])
	switch {
	case len(fields) > 0 && strings.HasPrefix(fields[0], "@"):
		fields = fields[:1]
	case len(fields) >= 5:
		fields = fields[:5]
	default:
		return cronrule.Rule{}
	}
	rule, _ := cronrule.Parse(strings.TrimSuffix(strings.Join(fields, " "), ","), 1)
	return rule
}
