package bgjob

import (
	"strconv"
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

func TestRateLowBaselineClimbsAndDetectsCollapse(t *testing.T) {
	var tr rateTracker
	at := time.Now()
	at, _ = feedRate(t, &tr, "line", at, 0, 1, 30, false)
	at, _ = feedRate(t, &tr, "line", at, 30, 200, 30, false)
	_, v := feedRate(t, &tr, "line", at, 6030, 10, rateLowStreakNeeded, false)
	if !v.degraded {
		t.Fatal("low baseline froze the observation window")
	}
}

func TestRateRestartRetainsHealthyReference(t *testing.T) {
	var tr rateTracker
	j := w.Job{ID: "line"}
	now := time.Now()
	var count int64
	observe := func(delta int64) rateVerdict {
		now = now.Add(time.Minute)
		count += delta
		return tr.observeJob(&j, rateSnapshot(count), now)
	}
	for range 15 {
		observe(200)
	}
	for range rateLowStreakNeeded {
		observe(15)
	}
	if j.ProbeSpec.HealthyRate != 200 {
		t.Fatalf("missing reference: %+v", j)
	}
	j.AlertState, j.ReasonCode = "stalled", throughputDegraded
	tr = rateTracker{}
	for _, delta := range []int64{15, 1} {
		for range 30 {
			if v := observe(delta); !v.hold && !v.degraded {
				t.Fatalf("accepted degraded restart plateau %d", delta)
			}
		}
	}
	if v := observe(200); !v.degraded {
		t.Fatal("single interval cleared incident")
	}
	if v := observe(200); v.hold || v.degraded || j.ProbeSpec.HealthyRate != 0 {
		t.Fatal("healthy throughput failed to recover")
	}
}

func TestRateLegacyLatchRequiresSustainedRecovery(t *testing.T) {
	var tr rateTracker
	at, v := feedRate(t, &tr, "line", time.Now(), 0, 1, 30, true)
	if !v.hold {
		t.Fatal("forgot existing episode")
	}
	_, v = feedRate(t, &tr, "line", at, 30, 100, rateHealthyStreak, true)
	if v.hold || v.degraded {
		t.Fatal("legacy episode did not recover")
	}
}

func TestRateFinishingCounterOnlyAdvancesOnce(t *testing.T) {
	var tr rateTracker
	at := time.Now()
	tr.observe("line", rateSnapshot(99), at, false)
	s := rateSnapshot(100)
	s.Total = s.Processed
	for i := 1; i <= 3; i++ {
		if v := tr.observe("line", s, at.Add(time.Duration(i)*time.Minute), false); v.advanced != (i == 1) {
			t.Fatalf("step %d: %+v", i, v)
		}
	}
}

func TestRateCapacityEvictsOldestOnly(t *testing.T) {
	var tr rateTracker
	at := time.Now()
	for i := 0; i < rateMaxTrackedLines; i++ {
		tr.observe(w.JobID(strconv.Itoa(i)), rateSnapshot(0), at.Add(time.Duration(i)*time.Second), false)
	}
	tr.observe("0", rateSnapshot(1), at.Add(5*time.Minute), false)
	tr.observe("extra", rateSnapshot(0), at.Add(6*time.Minute), false)
	if len(tr.lines) != rateMaxTrackedLines || tr.lines["1"] != nil || tr.lines["0"] == nil || tr.lines["extra"] == nil {
		t.Fatal("capacity eviction discarded live history")
	}
}
