package bgjob

import (
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

func rateSnapshot(count int64) w.JobSnapshot {
	return w.JobSnapshot{State: w.StateRunning, Processed: &count}
}

func feedRate(t *testing.T, tracker *rateTracker, id w.JobID, at time.Time, count int64, delta int64, steps int, latched bool) (time.Time, rateVerdict) {
	t.Helper()
	var verdict rateVerdict
	for i := 0; i < steps; i++ {
		at = at.Add(time.Minute)
		count += delta
		verdict = tracker.observe(id, rateSnapshot(count), at, latched)
	}
	return at, verdict
}

func TestRateLearnsBaselineAndAlertsOnOrderOfMagnitudeDrop(t *testing.T) {
	tracker := &rateTracker{}
	id := w.JobID("job-a")
	start := time.Date(2030, 2, 3, 4, 0, 0, 0, time.UTC)
	at := start
	count := int64(1000)
	if got := tracker.observe(id, rateSnapshot(count), at, false); got.degraded || got.hold {
		t.Fatalf("first sample cannot establish a rate: %+v", got)
	}
	at, _ = feedRate(t, tracker, id, at, count, 100, 12, false)
	count += 12 * 100

	var got rateVerdict
	for i := 0; i < rateLowStreakNeeded; i++ {
		at = at.Add(time.Minute)
		got = tracker.observe(id, rateSnapshot(count), at, false)
	}
	if !got.degraded {
		t.Fatalf("three near-zero intervals did not degrade throughput: %+v", got)
	}
	if line := tracker.lines[id]; line == nil || !line.alerting {
		t.Fatal("degradation was not latched")
	}

	at, got = feedRate(t, tracker, id, at, count, 100, 1, false)
	count += 100
	if !got.degraded {
		t.Fatal("one healthy interval must not clear the episode")
	}
	at, got = feedRate(t, tracker, id, at, count, 100, 1, false)
	if got.degraded || got.hold {
		t.Fatalf("two healthy intervals should recover: %+v", got)
	}
	if line := tracker.lines[id]; line.rearmAt.IsZero() || !line.rearmAt.After(at) {
		t.Fatal("recovery did not set a rearm cooldown")
	}
}

func TestRateIgnoresLowTrafficBaseline(t *testing.T) {
	tracker := &rateTracker{}
	id := w.JobID("job-b")
	at := time.Date(2030, 2, 3, 5, 0, 0, 0, time.UTC)
	count := int64(100)
	tracker.observe(id, rateSnapshot(count), at, false)
	at, _ = feedRate(t, tracker, id, at, count, 1, 12, false)
	count += 12
	for i := 0; i < 8; i++ {
		at = at.Add(time.Minute)
		if got := tracker.observe(id, rateSnapshot(count), at, false); got.degraded || got.hold {
			t.Fatalf("low-volume baseline produced an alert at step %d: %+v", i, got)
		}
	}
}

func TestRateCounterResetAndRestStartANewSeries(t *testing.T) {
	tracker := &rateTracker{}
	id := w.JobID("job-c")
	at := time.Date(2030, 2, 3, 6, 0, 0, 0, time.UTC)
	count := int64(5000)
	tracker.observe(id, rateSnapshot(count), at, false)
	at, _ = feedRate(t, tracker, id, at, count, 50, 12, false)

	at = at.Add(time.Minute)
	got := tracker.observe(id, rateSnapshot(7), at, false)
	if got.degraded || got.hold || got.advanced {
		t.Fatalf("counter reset treated as collapse: %+v", got)
	}
	if line := tracker.lines[id]; len(line.samples) != 0 {
		t.Fatal("counter reset kept the old baseline")
	}

	at, _ = feedRate(t, tracker, id, at, 7, 50, 12, false)
	tracker.inactive(id, w.StateResting)
	line := tracker.lines[id]
	if line.haveLast || len(line.samples) != 0 {
		t.Fatal("rest interval was included in the rate baseline")
	}
	tracker.inactive(id, w.StateCompleted)
	if _, ok := tracker.lines[id]; ok {
		t.Fatal("completed line remained tracked")
	}
}

func TestRateRearmCooldownSuppressesImmediateReopen(t *testing.T) {
	tracker := &rateTracker{}
	id := w.JobID("job-d")
	at := time.Date(2030, 2, 3, 7, 0, 0, 0, time.UTC)
	line := &rateLine{haveLast: true, lastAt: at, lastCount: 1000, alerting: false,
		rearmAt: at.Add(rateRearmCooldown)}
	for i := 0; i < rateMinIntervals; i++ {
		line.samples = append(line.samples, rateSample{at: at.Add(-time.Duration(20-i*5) * time.Minute), delta: 100, rate: 100})
	}
	tracker.lines = map[w.JobID]*rateLine{id: line}
	at = at.Add(time.Minute)
	got := tracker.observe(id, rateSnapshot(1000), at, false)
	if got.degraded || got.hold {
		t.Fatalf("rearm cooldown reopened an incident: %+v", got)
	}
}

func TestRateLatchedEpisodeHoldsUntilHealthyBaselineRecovers(t *testing.T) {
	j := w.Job{AlertState: "stalled", ReasonCode: "throughput_degraded"}
	if !throughputEpisodeLatched(j) {
		t.Fatal("throughput episode was not recognized")
	}
	j.LatestReasonCode = throughputDegraded
	j.ReasonCode = "stalled"
	if !throughputEpisodeLatched(j) {
		t.Fatal("latest throughput diagnostic was not recognized")
	}
	j.AlertState, j.ReasonCode = "healthy", throughputDegraded
	if throughputEpisodeLatched(j) {
		t.Fatal("a healthy job must not latch")
	}

	tracker := &rateTracker{}
	id := w.JobID("job-e")
	at := time.Date(2030, 2, 3, 8, 0, 0, 0, time.UTC)
	got := tracker.observe(id, rateSnapshot(100), at, true)
	if !got.hold {
		t.Fatal("missing restart baseline must hold the existing episode")
	}
}
