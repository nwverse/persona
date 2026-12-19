package bgjob

import (
	"sort"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

// Throughput policy is deliberately generic: it learns each line's own work
// counter and never assumes what one counted unit means.
const (
	rateMinIntervals    = 4
	rateMinBaselineSpan = 10 * time.Minute
	rateBaselineWindow  = 24
	rateMinMedianDelta  = 10.0
	rateLowNumerator    = 1
	rateLowDenominator  = 10
	rateLowStreakNeeded = 3
	rateHealthyStreak   = 2
	rateRearmCooldown   = 15 * time.Minute
	rateMaxIntervalGap  = 30 * time.Minute
	rateMaxTrackedLines = 256
	ratePruneAfter      = 6 * time.Hour
	throughputDegraded  = "throughput_degraded"
)

type rateSample struct {
	at    time.Time
	delta int64
	rate  float64
}

type rateLine struct {
	haveLast      bool
	lastAt        time.Time
	lastCount     int64
	samples       []rateSample
	lowStreak     int
	healthyStreak int
	alerting      bool
	rearmAt       time.Time
	lastSeen      time.Time
}

type rateVerdict struct {
	degraded bool
	hold     bool
	advanced bool
}

type rateTracker struct {
	lines map[w.JobID]*rateLine
}

func (t *rateTracker) observe(id w.JobID, s w.JobSnapshot, now time.Time, latched bool) rateVerdict {
	if t.lines == nil {
		t.lines = make(map[w.JobID]*rateLine)
	}
	if len(t.lines) >= rateMaxTrackedLines {
		for key, line := range t.lines {
			if now.Sub(line.lastSeen) > ratePruneAfter {
				delete(t.lines, key)
			}
		}
		if len(t.lines) >= rateMaxTrackedLines {
			clear(t.lines)
		}
	}
	line := t.lines[id]
	if line == nil {
		line = &rateLine{}
		t.lines[id] = line
	}
	line.lastSeen = now
	if latched {
		line.alerting = true
	}
	if s.Processed == nil || now.IsZero() {
		return rateVerdict{hold: latched}
	}
	count := *s.Processed
	if s.Total != nil && *s.Total > 0 && count >= *s.Total {
		line.resetBaseline()
		line.alerting = false
		return rateVerdict{advanced: true}
	}
	if !line.haveLast {
		line.haveLast, line.lastAt, line.lastCount = true, now, count
		return rateVerdict{hold: latched}
	}
	if !now.After(line.lastAt) {
		return rateVerdict{hold: latched}
	}
	dt := now.Sub(line.lastAt)
	if dt > rateMaxIntervalGap {
		line.resetBaseline()
		line.haveLast, line.lastAt, line.lastCount = true, now, count
		return rateVerdict{hold: latched}
	}
	if count < line.lastCount {
		// A restarted or backfilled counter is a new series, not a collapse.
		line.resetBaseline()
		line.lowStreak, line.healthyStreak = 0, 0
		line.haveLast, line.lastAt, line.lastCount = true, now, count
		return rateVerdict{hold: latched}
	}
	delta := count - line.lastCount
	line.lastAt, line.lastCount = now, count
	advanced := delta > 0
	baselineRate, baselineDelta, span, ready := line.baseline(now)
	if !ready {
		line.append(rateSample{at: now, delta: delta, rate: float64(delta) / dt.Minutes()})
		return rateVerdict{hold: latched, advanced: advanced}
	}
	if now.Before(line.rearmAt) && !line.alerting {
		line.lowStreak, line.healthyStreak = 0, 0
		return rateVerdict{advanced: advanced}
	}
	if baselineRate <= 0 || baselineDelta < rateMinMedianDelta {
		// Tiny or idle baselines are too noisy for an order-of-magnitude rule.
		line.lowStreak = 0
		return rateVerdict{hold: latched, advanced: advanced}
	}
	currentRate := float64(delta) / dt.Minutes()
	low := currentRate*rateLowDenominator <= baselineRate*rateLowNumerator
	if low {
		line.healthyStreak = 0
		line.lowStreak++
		if line.lowStreak >= rateLowStreakNeeded {
			line.alerting = true
		}
		return rateVerdict{degraded: line.alerting, hold: latched && !line.alerting, advanced: advanced}
	}
	line.lowStreak = 0
	if line.alerting {
		line.healthyStreak++
		if line.healthyStreak < rateHealthyStreak {
			return rateVerdict{degraded: true, advanced: advanced}
		}
		line.alerting = false
		line.healthyStreak = 0
		line.rearmAt = now.Add(rateRearmCooldown)
		line.resetBaseline()
		return rateVerdict{advanced: advanced}
	}
	line.healthyStreak = 0
	line.append(rateSample{at: now, delta: delta, rate: currentRate})
	return rateVerdict{advanced: advanced}
}

func (t *rateTracker) inactive(id w.JobID, state w.JobState) {
	line := t.lines[id]
	if line == nil {
		return
	}
	if state == w.StateCompleted {
		delete(t.lines, id)
		return
	}
	// Do not measure across a legal rest, pause, outage or failed attempt.
	line.haveLast = false
	line.resetBaseline()
	line.lowStreak, line.healthyStreak = 0, 0
}

func (l *rateLine) resetBaseline() {
	l.samples = nil
}

func (l *rateLine) append(sample rateSample) {
	l.samples = append(l.samples, sample)
	if len(l.samples) > rateBaselineWindow {
		copy(l.samples, l.samples[len(l.samples)-rateBaselineWindow:])
		l.samples = l.samples[:rateBaselineWindow]
	}
}

func (l *rateLine) baseline(now time.Time) (rate, delta float64, span time.Duration, ok bool) {
	if len(l.samples) < rateMinIntervals {
		return 0, 0, 0, false
	}
	span = now.Sub(l.samples[0].at)
	if span < rateMinBaselineSpan {
		return 0, 0, span, false
	}
	rates := make([]float64, len(l.samples))
	deltas := make([]float64, len(l.samples))
	for i, sample := range l.samples {
		rates[i], deltas[i] = sample.rate, float64(sample.delta)
	}
	return median(rates), median(deltas), span, true
}

func median(values []float64) float64 {
	sort.Float64s(values)
	n := len(values)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return values[n/2]
	}
	return (values[n/2-1] + values[n/2]) / 2
}

func throughputEpisodeLatched(j w.Job) bool {
	if j.AlertState != "stalled" && j.AlertState != "resting_overdue" {
		return false
	}
	return j.ReasonCode == throughputDegraded || j.LatestReasonCode == throughputDegraded
}
