package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func gapTestApp(t *testing.T, now time.Time) *app {
	t.Helper()
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.DailyAt = "03:30"
	return a
}

func seedGapRunRange(t *testing.T, a *app, from, to string, skip ...string) {
	t.Helper()
	skipped := map[string]bool{}
	for _, day := range skip {
		skipped[day] = true
	}
	start, err := time.Parse("2006-01-02", from)
	if err != nil {
		t.Fatal(err)
	}
	end, err := time.Parse("2006-01-02", to)
	if err != nil {
		t.Fatal(err)
	}
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		day := d.Format("2006-01-02")
		if !skipped[day] {
			seedValidCompletedDailyRun(a, day, d.Add(28*time.Hour))
		}
	}
}

func recordGapStarts(t *testing.T, a *app, calls *[]string) {
	t.Helper()
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		*calls = append(*calls, kind+" "+period)
		if kind == "daily" {
			day, err := time.Parse("2006-01-02", period)
			if err != nil {
				t.Errorf("invalid daily period %q: %v", period, err)
			} else {
				seedValidCompletedDailyRun(a, period, day.Add(28*time.Hour))
			}
		}
		return true
	}
}

func wantGapCalls(t *testing.T, calls *[]string, want ...string) {
	t.Helper()
	if !slices.Equal(*calls, want) {
		t.Fatalf("calls = %v, want %v", *calls, want)
	}
}

func TestTickCatchupRunsYesterdayThenFiveMissingDaysInOrder(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	calls := &[]string{}
	recordGapStarts(t, a, calls)

	for i := 0; i < 7; i++ {
		a.tick(context.Background())
	}
	wantGapCalls(t, calls,
		"daily 2027-01-05", "daily 2027-01-01", "daily 2027-01-02",
		"daily 2027-01-03", "daily 2027-01-04")
}

func TestTickCatchupDisabledWhenDailyAtEmpty(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	a.c.Cfg.DailyAt = ""
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	calls := capturePasses(a)

	a.tick(context.Background())
	a.tick(context.Background())
	wantGapCalls(t, calls)
}

func TestTickCatchupFreshInstallDoesNotInventHistory(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	calls := &[]string{}
	recordGapStarts(t, a, calls)

	a.tick(context.Background())
	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-05")
}

func TestTickCatchupDoesNotBackfillBeforeFirstRun(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	calls := capturePasses(a)

	a.tick(context.Background())
	a.tick(context.Background())
	wantGapCalls(t, calls)
}

func TestTickBlockedYesterdayDoesNotReleaseOlderCatchup(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedDailyBackoff(a, "2027-01-05", 1, now.Add(time.Hour))
	calls := capturePasses(a)

	a.tick(context.Background())
	wantGapCalls(t, calls)
}

func TestTickPendingCheckpointStillRunsBeforeNewGaps(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	writeAppCheckpointMeta(t, a.c.St.Dir, "2027-01-02", curate.DailyStageS2)
	calls := capturePasses(a)

	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-02")
}

func TestTickFailedCatchupDayDoesNotBlockNextDay(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	seedDailyBackoff(a, "2027-01-01", 1, now.Add(time.Hour))
	calls := capturePasses(a)

	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-02")
}

func TestFiveRealCatchupFailuresStayVisibleAndDoNotBlockNextDay(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	a.c.Now = func() time.Time { return now }
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	const failedDay = "2027-01-01"
	for failures := 1; failures <= len(dailyBackoffSchedule); failures++ {
		failAllReads(a)
		a.tick(context.Background())
		waitUntilIdle(t, a, 15*time.Second)
		if _, got, ok := a.dailyBackoffUntil(failedDay); !ok || got != failures {
			t.Fatalf("failure %d: backoff ok=%v failures=%d", failures, ok, got)
		}
		if failures < len(dailyBackoffSchedule) {
			now = now.Add(dailyBackoffDuration(failures) + time.Minute)
		}
	}

	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	calls := capturePasses(a)
	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-02")
	status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	visible := false
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "Daily failure backoff:") && strings.Contains(line, failedDay) {
			visible = true
		}
		if strings.HasPrefix(line, "Daily checkpoint: "+failedDay+" ") {
			visible = true
		}
	}
	if !visible {
		t.Fatalf("failed day disappeared from status:\n%s", status)
	}
	if ready, missing := a.weeklyDaysReady(curate.ISOWeek(failedDay), map[string]bool{failedDay: true}); !ready {
		t.Fatalf("weekly did not use its existing post-backoff release: missing=%v", missing)
	}
}

func TestFiveFailuresWithoutCheckpointDoNotRetireCatchup(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	seedDailyBackoff(a, "2027-01-01", len(dailyBackoffSchedule), now.Add(-time.Minute))
	calls := capturePasses(a)

	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-01")
}

func TestRealCatchupFailureUsesScheduledDailyBackoff(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	failAllReads(a)

	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if _, failures, ok := a.dailyBackoffUntil("2027-01-01"); !ok || failures != 1 {
		t.Fatalf("catch-up backoff: ok=%v failures=%d, want one scheduled failure", ok, failures)
	}
}

type noRecentSource struct{ kbsrc.Source }

func (noRecentSource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return nil, nil
}

func TestTickEmptyCatchupDayCompletesOnce(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	a.c.Src = noRecentSource{a.c.Src}

	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if !a.ran("daily", "2027-01-01") {
		t.Fatalf("empty catch-up day did not complete: %v", a.lastErr)
	}
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)

	a.c.St.Lock()
	runs := 0
	for _, r := range a.c.St.S.Runs {
		if r != nil && r.Kind == "daily" && r.Period == "2027-01-01" && r.Finished != "" {
			runs++
		}
	}
	a.c.St.Unlock()
	if runs != 1 {
		t.Fatalf("finished runs for empty day = %d, want 1", runs)
	}
}

func TestTickManualRerunClaimsStayManual(t *testing.T) {
	for _, mode := range []string{"range", "queue", "force"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
			a := gapTestApp(t, now)
			seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
			seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
			switch mode {
			case "range":
				a.c.Cfg.RerunRange = "2027-01-02..2027-01-02"
			case "queue":
				if _, err := a.c.QueueRerun("2027-01-02", "2027-01-02", "2027-01-06", false); err != nil {
					t.Fatal(err)
				}
			case "force":
				if _, err := a.c.QueueRerun("2027-01-02", "2027-01-02", "2027-01-06", true); err != nil {
					t.Fatal(err)
				}
			}
			calls := &[]string{}
			recordGapStarts(t, a, calls)
			for i := 0; i < 4; i++ {
				a.tick(context.Background())
			}
			wantGapCalls(t, calls,
				"daily 2027-01-01", "daily 2027-01-03", "daily 2027-01-04", "daily 2027-01-02")
		})
	}
}

func TestTickUpgradeDuringManualRangeDoesNotRepeatFinishedDays(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedGapRunRange(t, a, "2026-12-31", "2027-01-05")
	a.c.Cfg.RerunRange = "2027-01-01..2027-01-04"
	a.c.St.Lock()
	a.c.St.S.Reruns = append(a.c.St.S.Reruns,
		"2027-01-01@"+schema.DailyPrompt, "2027-01-02@"+schema.DailyPrompt)
	a.c.St.Unlock()
	calls := capturePasses(a)

	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-03")
}

func TestTickBackfillDayWithRunIsNotRepeated(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedGapRunRange(t, a, "2026-12-20", "2027-01-05")
	a.c.St.S.Backfill = &store.Backfill{
		From: "2026-12-20", To: "2027-01-04", Next: "", Finished: "2027-01-05T04:00:00Z",
	}
	calls := capturePasses(a)

	a.tick(context.Background())
	wantGapCalls(t, calls)
}

func TestTickPauseAndResumeCatchup(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedValidCompletedDailyRun(a, "2026-12-31", time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC))
	seedValidCompletedDailyRun(a, "2027-01-05", time.Date(2027, 1, 6, 4, 0, 0, 0, time.UTC))
	calls := capturePasses(a)

	a.c.SetPauseBackground(true)
	a.tick(context.Background())
	wantGapCalls(t, calls)
	a.c.SetPauseBackground(false)
	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-01")
}

func TestCatchupStatusShowsWaitingAndOldOnly(t *testing.T) {
	now := time.Date(2027, 1, 6, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedGapRunRange(t, a, "2026-12-01", "2027-01-05", "2026-12-10", "2027-01-02")
	calls := &[]string{}
	recordGapStarts(t, a, calls)

	a.tick(context.Background())
	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2027-01-02")
	status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, candidate := range strings.Split(status, "\n") {
		if strings.HasPrefix(candidate, "Daily catch-up waiting:") {
			line = candidate
		}
	}
	if line == "" {
		t.Fatalf("missing catch-up status line:\n%s", status)
	}
	for _, want := range []string{"Daily catch-up waiting: none", "2026-12-10", "older than 14 days"} {
		if !strings.Contains(line, want) {
			t.Fatalf("catch-up status %q missing %q", line, want)
		}
	}
	if strings.Contains(line, "2027-01-03") || strings.Contains(line, "five failed attempts") {
		t.Fatalf("recent failure policy leaked into status: %q", line)
	}
}

func TestWeeklyWaitsForIncompleteWeekThenRunsAfterDaily(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.DailyAt = "03:30"
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W47"))
	a.ov = nil
	finishReportLedger(a, "2026-W47")
	days, err := curate.WeekDays("2026-W48")
	if err != nil {
		t.Fatal(err)
	}
	skip := days[2]
	seedWeekDailyRuns(t, a, "2026-W48", skip)
	seedValidCompletedDailyRun(a, "2026-12-06", time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC))
	calls := &[]string{}
	recordGapStarts(t, a, calls)

	a.tick(context.Background())
	wantGapCalls(t, calls, "daily "+skip)
	a.tick(context.Background())
	if len(*calls) != 2 || (*calls)[1] != "weekly 2026-W48" {
		t.Fatalf("calls = %v, want daily %s then weekly 2026-W48", *calls, skip)
	}
}

func TestCompletedWeekRunsBeforeFollowingWeeksMissingDays(t *testing.T) {
	now := time.Date(2027, 1, 4, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.DailyAt = "03:30"
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W51"))
	a.ov = nil
	finishReportLedger(a, "2026-W51")
	seedWeekDailyRuns(t, a, "2026-W52", "")
	seedValidCompletedDailyRun(a, "2027-01-03", time.Date(2027, 1, 4, 4, 0, 0, 0, time.UTC))
	calls := capturePasses(a)

	a.tick(context.Background())
	wantGapCalls(t, calls, "weekly 2026-W52")
}

type classRecordingModel struct {
	model.Model
	classes []string
}

func (m *classRecordingModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.classes = append(m.classes, model.ClassOf(ctx))
	return m.Model.Complete(ctx, r)
}

func TestDailyGapPlanUsesPureDatesInLocalZone(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2027, 1, 6, 9, 0, 0, 0, loc)
	a := gapTestApp(t, now)
	a.c.Loc = loc
	a.c.Cfg.DailyAt = "23:00"
	seedValidCompletedDailyRun(a, "2026-12-01", time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC))
	calls := capturePasses(a)
	a.tick(context.Background())
	wantGapCalls(t, calls, "daily 2026-12-23")

	plan := a.dailyGapPlan(now, true)
	for _, day := range append(append([]string{}, plan.waiting...), plan.inactive...) {
		if day == "2027-01-05" {
			t.Fatalf("yesterday must stay with the existing scheduler: %+v", plan)
		}
	}
	count := 0
	for _, day := range plan.waiting {
		if day == "2026-12-23" {
			count++
		}
	}
	for _, day := range plan.inactive {
		if day == "2026-12-23" {
			count++
		}
	}
	if count != 1 || !slices.Contains(plan.waiting, "2026-12-23") || slices.Contains(plan.inactive, "2026-12-23") {
		t.Fatalf("cutoff day must appear once in waiting: %+v", plan)
	}
}

func TestDailyGapPlanExcludesYesterdayAfterFirstRun(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2027, 1, 6, 9, 0, 0, 0, loc)
	a := gapTestApp(t, now)
	a.c.Loc = loc
	seedValidCompletedDailyRun(a, "2027-01-01", time.Date(2027, 1, 2, 4, 0, 0, 0, time.UTC))

	plan := a.dailyGapPlan(now, true)
	for _, day := range append(append([]string{}, plan.waiting...), plan.inactive...) {
		if day == "2027-01-05" {
			t.Fatalf("yesterday must stay with the existing scheduler: %+v", plan)
		}
	}
}

func TestStartDoesNotWaitForStoreLock(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		period  string
		catchup bool
	}{
		{name: "catchup", kind: "daily", period: "2026-11-04", catchup: true},
		{name: "weekly", kind: "weekly", period: "2026-W45"},
		{name: "yesterday", kind: "daily", period: "2026-11-08"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC)
			a := gapTestApp(t, now)
			seedGapRunRange(t, a, "2026-11-03", "2026-11-08", "2026-11-04")
			recorder := &classRecordingModel{Model: a.c.Model}
			a.c.Model = recorder
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.catchup {
				ctx = withBackgroundCuration(ctx)
			}

			a.c.St.Lock()
			startedCh := make(chan bool, 1)
			go func() { startedCh <- a.start(ctx, tc.kind, tc.period) }()
			select {
			case started := <-startedCh:
				if !started {
					t.Fatal("start was not accepted")
				}
			case <-time.After(time.Second):
				a.c.St.Unlock()
				t.Fatal("start blocked behind the store lock")
			}
			if !tc.catchup {
				cancel()
			}
			a.c.St.Unlock()
			waitUntilIdle(t, a, 15*time.Second)
			if tc.catchup {
				if len(recorder.classes) == 0 {
					t.Fatal("synthetic catch-up made no model calls")
				}
				for _, class := range recorder.classes {
					if class != model.ClassRegular {
						t.Fatalf("model classes = %v, want all %q", recorder.classes, model.ClassRegular)
					}
				}
			}
		})
	}
}

func TestRealCatchupUsesScheduledDailyClass(t *testing.T) {
	now := time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC)
	a := gapTestApp(t, now)
	seedGapRunRange(t, a, "2026-11-03", "2026-11-08", "2026-11-04")
	recorder := &classRecordingModel{Model: a.c.Model}
	a.c.Model = recorder

	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if len(recorder.classes) == 0 {
		t.Fatal("synthetic catch-up made no model calls; cannot verify its cost class")
	}
	for _, class := range recorder.classes {
		if class != model.ClassRegular {
			t.Fatalf("model classes = %v, want all %q", recorder.classes, model.ClassRegular)
		}
	}
}
