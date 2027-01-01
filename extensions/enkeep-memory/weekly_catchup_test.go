package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func seedWeekDailyRuns(t *testing.T, a *app, week, skip string) {
	t.Helper()
	days, err := curate.WeekDays(week)
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range days {
		if day == skip {
			continue
		}
		end, _ := time.Parse("2006-01-02", day)
		seedValidCompletedDailyRun(a, day, end.Add(28*time.Hour))
	}
}

func capturePasses(a *app) *[]string {
	calls := &[]string{}
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		*calls = append(*calls, kind+" "+period)
		return true
	}
	return calls
}

func finishReportLedger(a *app, week string) {
	_ = saveLedger(a.c.St.Dir, &weeklyLedger{Week: week, Pushed: true})
}

func writeQueuedRerun(t *testing.T, a *app, day, today string, force bool) {
	t.Helper()
	a.rerunsMu.Lock()
	defer a.rerunsMu.Unlock()
	q := append(a.readReruns(), queuedRerun{From: day, To: day, Today: today, Force: force})
	b, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.rerunsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWeeklyCatchupStartsOldestNextWeek(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W47"))
	a.ov = nil
	finishReportLedger(a, "2026-W47")
	seedWeekDailyRuns(t, a, "2026-W48", "")
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "weekly 2026-W48" {
		t.Fatalf("calls = %v, want only weekly 2026-W48", *calls)
	}
}

func TestWeeklyCatchupMissingRerunDayBlocksWeekAndRunsDaily(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W47"))
	a.ov = nil
	finishReportLedger(a, "2026-W47")
	days, _ := curate.WeekDays("2026-W48")
	skip := days[2]
	seedWeekDailyRuns(t, a, "2026-W48", skip)
	if _, err := a.c.QueueRerun(skip, skip, now.Format("2006-01-02"), false); err != nil {
		t.Fatal(err)
	}
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "daily "+skip {
		t.Fatalf("calls = %v, want queued daily %s and no weekly", *calls, skip)
	}
}

func TestWeeklyCatchupReleasesWeekWhenMissingDayHasNoQueue(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W47"))
	a.ov = nil
	finishReportLedger(a, "2026-W47")
	days, _ := curate.WeekDays("2026-W48")
	skip := days[2]
	seedWeekDailyRuns(t, a, "2026-W48", skip)
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "weekly 2026-W48" {
		t.Fatalf("calls = %v, want released weekly 2026-W48", *calls)
	}
}

func TestOldFailedRerunDayDoesNotBlockWeekly(t *testing.T) {
	now := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W46"))
	a.ov = nil
	finishReportLedger(a, "2026-W46")
	days, _ := curate.WeekDays("2026-W47")
	skip := days[2]
	seedWeekDailyRuns(t, a, "2026-W47", skip)
	a.c.St.S.RerunQueue = []string{skip}
	a.tried = append(a.tried, skip)
	seedDailyBackoff(a, skip, 1, now.Add(time.Hour))
	logs := &syncLogBuffer{}
	previous := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "weekly 2026-W47" {
		t.Fatalf("calls=%v, want weekly W47 despite unretryable old day", *calls)
	}
	if !strings.Contains(logs.String(), "weekly 2026-W47 starts with missing daily days") ||
		!strings.Contains(logs.String(), skip) {
		t.Fatalf("missing-day log does not name %s: %s", skip, logs.String())
	}
}

func TestWeeklyWaitsUntilBackoffScheduleExhausted(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures int
		wantWeek bool
	}{
		{name: "schedule_not_finished", failures: len(dailyBackoffSchedule) - 1},
		{name: "schedule_finished", failures: len(dailyBackoffSchedule), wantWeek: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
			a := newQueueRulingApp(t, &now)
			a.c.Cfg.WeeklyAt = "05:30"
			a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W47"))
			a.ov = nil
			finishReportLedger(a, "2026-W47")
			days, _ := curate.WeekDays("2026-W48")
			skip := days[3]
			seedWeekDailyRuns(t, a, "2026-W48", skip)
			if _, err := a.c.QueueRerun(skip, skip, now.Format("2006-01-02"), false); err != nil {
				t.Fatal(err)
			}
			seedDailyBackoff(a, skip, tc.failures, now.Add(time.Hour))
			calls := capturePasses(a)
			a.tick(context.Background())
			want := 0
			if tc.wantWeek {
				want = 1
			}
			if len(*calls) != want || (want == 1 && (*calls)[0] != "weekly 2026-W48") {
				t.Fatalf("failures=%d calls=%v, wantWeek=%v", tc.failures, *calls, tc.wantWeek)
			}
		})
	}
}

func TestUnfinishedDailyCheckpointBlocksWeekly(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W48"))
	a.ov = nil
	finishReportLedger(a, "2026-W48")
	const day = "2026-12-03"
	seedValidCompletedDailyRun(a, day, time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC))
	a.c.St.S.Reruns = append(a.c.St.S.Reruns, day+"@"+schema.DailyPrompt)
	writeAppCheckpointMeta(t, a.c.St.Dir, day, curate.DailyStageS6)
	seedDailyBackoff(a, day, 1, now.Add(time.Hour))
	calls := capturePasses(a)
	a.tick(context.Background())
	for _, call := range *calls {
		if call == "weekly 2026-W49" {
			t.Fatalf("weekly started with an unfinished daily checkpoint: %v", *calls)
		}
	}
}

func TestWeeklyEarlyWeeklyAtStillWaitsForYesterday(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.DailyAt = "23:00"
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W48"))
	a.ov = nil
	finishReportLedger(a, "2026-W48")
	days, _ := curate.WeekDays("2026-W49")
	skip := days[6]
	seedWeekDailyRuns(t, a, "2026-W49", skip)
	calls := capturePasses(a)
	a.tick(context.Background())
	for _, call := range *calls {
		if call == "weekly 2026-W49" {
			t.Fatalf("weekly started before yesterday finished: %v", *calls)
		}
	}
}

func TestLatestCompletedWeekIgnoresOlderCheckpoint(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W51"))
	cp := &curate.WeeklyCheckpoint{Version: 1, Week: "2026-W40"}
	if err := curate.SaveWeeklyCheckpoint(a.c.St.Dir, cp); err != nil {
		t.Fatal(err)
	}
	if got, ok := a.latestCompletedWeek("2026-W51"); !ok || got != "2026-W51" {
		t.Fatalf("latest = %s ok=%v, want W51", got, ok)
	}
	cp.Week = "2026-W52"
	if err := curate.SaveWeeklyCheckpoint(a.c.St.Dir, cp); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.latestCompletedWeek("2026-W52"); got != "2026-W52" {
		t.Fatalf("latest = %s, want unfinished W52", got)
	}
}

func TestWeeklyCatchupDoesNotBackfillHistoricalGaps(t *testing.T) {
	now := time.Date(2027, 1, 4, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W48"), weeklyRun("2026-W51"))
	a.ov = nil
	finishReportLedger(a, "2026-W51")
	seedWeekDailyRuns(t, a, "2026-W52", "")
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "weekly 2026-W52" {
		t.Fatalf("calls = %v, want only next week W52, not W49/W50", *calls)
	}
}

func TestWeeklyCatchupIgnoresManuallyRunCurrentWeek(t *testing.T) {
	now := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W50"))
	a.ov = nil
	seedWeekDailyRuns(t, a, "2026-W49", "")
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "weekly 2026-W49" {
		t.Fatalf("calls = %v, want previous week W49", *calls)
	}
}

func TestLatestCompletedWeekReportsUnavailableState(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.St = nil
	if _, ok := a.latestCompletedWeek("2026-W49"); ok {
		t.Fatal("missing state snapshot must not look like an empty run history")
	}
}

func TestWeeklyCatchupFinishesOverviewBeforeNextWeek(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W48"))
	a.ov, _ = overview.Open("")
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != kindOverview+" 2026-W48" {
		t.Fatalf("calls = %v, want overview W48 before W49", *calls)
	}
}

func TestCatchupWeeklyReportPushesOnceAcrossRestart(t *testing.T) {
	a, pid, _ := overviewApp(t)
	h := &notifyHub{}
	a.hubAPI = h
	a.hubLoc = time.UTC
	now := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	for _, week := range []string{"2026-W52", "2026-W53"} {
		a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun(week))
		_ = a.ov.Update(func(s *overview.State) (bool, error) {
			s.Weeks[week] = &overview.Run{Period: week, Changed: []string{pid}}
			return true, nil
		})
		if err := a.weeklyTick(context.Background(), now, week); err != nil {
			t.Fatal(err)
		}
		a.tried = nil
		if err := a.weeklyTick(context.Background(), now, week); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.sent) != 2 {
		t.Fatalf("sent %d reports, want one for each week", len(h.sent))
	}
}

func TestWeekAfterSundayIsDecemberMonthMonday(t *testing.T) {
	next, after := nextWeek("2026-W53")
	if next != "2027-W01" || after.Format("2006-01-02") != "2027-01-04" {
		t.Fatalf("next=%s after=%s", next, after)
	}
	now := time.Date(2027, 1, 4, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.ov, _ = overview.Open("")
	_ = a.ov.Update(func(s *overview.State) (bool, error) {
		s.Weeks["2026-W53"] = &overview.Run{}
		return true, nil
	})
	if month := a.monthDue(after, "2026-W53"); month != "2026-12" {
		t.Fatalf("month = %q, want 2026-12", month)
	}
}

func TestNormalMondayBeforeWeeklyAtDoesNotStart(t *testing.T) {
	now := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W48"))
	a.ov = nil
	finishReportLedger(a, "2026-W48")
	seedWeekDailyRuns(t, a, "2026-W49", "")
	calls := capturePasses(a)
	a.tick(context.Background())
	for _, call := range *calls {
		if call == "weekly 2026-W49" {
			t.Fatalf("weekly started before weekly_at: %v", *calls)
		}
	}
}

func TestWeeklyS11S12CheckpointResumesBeforeNextWeek(t *testing.T) {
	now := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W51"))
	a.ov = nil
	cp := &curate.WeeklyCheckpoint{Version: 1, Week: "2026-W52"}
	cp.MarkCompleted(curate.StageS11AutoApplyFinalize)
	if err := curate.SaveWeeklyCheckpoint(a.c.St.Dir, cp); err != nil {
		t.Fatal(err)
	}
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "weekly 2026-W52" {
		t.Fatalf("calls = %v, want resume W52", *calls)
	}
}

func TestWeeklyFailureBackoffDoesNotStarveRerunQueue(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W48"))
	a.ov = nil
	finishReportLedger(a, "2026-W48")
	cp := &curate.WeeklyCheckpoint{Version: 1, Week: "2026-W48"}
	if err := curate.SaveWeeklyCheckpoint(a.c.St.Dir, cp); err != nil {
		t.Fatal(err)
	}
	seedWeekDailyRuns(t, a, "2026-W49", "")
	days, _ := curate.WeekDays("2026-W49")
	day := days[1]
	if _, err := a.c.QueueRerun(day, day, now.Format("2006-01-02"), false); err != nil {
		t.Fatal(err)
	}
	seedDailyBackoff(a, triedKey("weekly", "2026-W48"), 1, now.Add(time.Hour))
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "daily "+day {
		t.Fatalf("calls = %v, want rerun daily despite weekly backoff", *calls)
	}
}

func TestTwoWeekCatchupRunsThroughTickOrder(t *testing.T) {
	now := time.Date(2027, 1, 11, 6, 0, 0, 0, time.UTC)
	a, pid, _ := overviewApp(t)
	h := &notifyHub{}
	a.hubAPI = h
	a.hubLoc = time.UTC
	a.c.Now = func() time.Time { return now }
	a.c.Cfg.DailyAt, a.c.Cfg.WeeklyAt = "", "23:59"
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W51"))
	_ = a.ov.Update(func(s *overview.State) (bool, error) {
		s.Weeks["2026-W51"] = &overview.Run{Changed: []string{pid}}
		return true, nil
	})
	finishReportLedger(a, "2026-W51")
	seedWeekDailyRuns(t, a, "2026-W52", "")
	seedWeekDailyRuns(t, a, "2026-W53", "")
	var calls []string
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		calls = append(calls, kind+" "+period)
		switch kind {
		case "weekly":
			if period == "2026-W53" {
				led := loadLedger(a.c.St.Dir)
				if led.Week != "2026-W52" || !led.Pushed || len(h.sent) != 1 {
					t.Fatalf("W53 started before W52 report: ledger=%+v reports=%d", led, len(h.sent))
				}
			}
			a.c.St.Lock()
			a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun(period))
			a.c.St.Unlock()
		case kindOverview:
			_ = a.ov.Update(func(s *overview.State) (bool, error) {
				s.Weeks[period] = &overview.Run{Changed: []string{pid}}
				return true, nil
			})
		case kindOverviewMonth:
			_ = a.ov.Update(func(s *overview.State) (bool, error) {
				s.Months[period] = &overview.Run{Changed: []string{pid}}
				return true, nil
			})
		}
		return true
	}
	for i := 0; i < 8; i++ {
		a.tick(context.Background())
	}
	order := []string{"weekly 2026-W52", kindOverview + " 2026-W52", "weekly 2026-W53", kindOverview + " 2026-W53", kindOverviewMonth + " 2026-12"}
	at := 0
	for _, want := range order {
		found := false
		for at < len(calls) {
			if calls[at] == want {
				found = true
				at++
				break
			}
			at++
		}
		if !found {
			t.Fatalf("missing %q in order from %v", want, calls)
		}
	}
	if len(h.sent) != 2 {
		t.Fatalf("reports = %d, want W52 and W53", len(h.sent))
	}
}

func TestForceRerunMissingDayBlocksWeekly(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W47"))
	a.ov = nil
	finishReportLedger(a, "2026-W47")
	days, _ := curate.WeekDays("2026-W48")
	skip := days[3]
	seedWeekDailyRuns(t, a, "2026-W48", skip)
	writeQueuedRerun(t, a, skip, now.Format("2006-01-02"), true)
	calls := capturePasses(a)
	a.tick(context.Background())
	for _, call := range *calls {
		if call == "weekly 2026-W48" {
			t.Fatalf("weekly ignored force-rerun day: %v", *calls)
		}
	}
}

type alwaysFailWeeklyModel struct{ calls atomic.Int32 }

func (m *alwaysFailWeeklyModel) Complete(context.Context, model.Request) (model.Response, error) {
	m.calls.Add(1)
	return model.Response{}, errors.New("synthetic weekly failure")
}

func TestWeeklyRealFailureBackoffAndRerunProgress(t *testing.T) {
	now := time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	seed(a)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W44"))
	a.ov = nil
	finishReportLedger(a, "2026-W44")
	seedWeekDailyRuns(t, a, "2026-W45", "")
	days, _ := curate.WeekDays("2026-W45")
	day := days[1]
	if _, err := a.c.QueueRerun(day, day, now.Format("2006-01-02"), false); err != nil {
		t.Fatal(err)
	}
	failModel := &alwaysFailWeeklyModel{}
	a.c.Model = failModel
	weeklyFailures := 0
	var calls []string
	a.startPassForTest = func(ctx context.Context, kind, period string) bool {
		if kind == "weekly" && weeklyFailures == 0 {
			weeklyFailures++
			return a.start(ctx, kind, period)
		}
		calls = append(calls, kind+" "+period)
		return true
	}
	a.tick(context.Background())
	waitUntilIdle(t, a, 20*time.Second)
	if failModel.calls.Load() == 0 {
		t.Fatal("weekly completed without invoking the failing model")
	}
	if _, failures, ok := a.dailyBackoffUntil(triedKey("weekly", "2026-W45")); !ok || failures != 1 {
		t.Fatalf("weekly failure not backed off: ok=%v failures=%d", ok, failures)
	}
	now = now.Add(time.Minute)
	a.tick(context.Background())
	if len(calls) != 1 || calls[0] != "daily "+day {
		t.Fatalf("one-minute retry calls=%v, want rerun daily", calls)
	}
	now = now.Add(5 * time.Minute)
	a.tick(context.Background())
	if len(calls) != 2 || calls[1] != "weekly 2026-W45" {
		t.Fatalf("after backoff calls=%v, want weekly retry", calls)
	}
}

func TestManualLaterWeekMovesPastFailingWeek(t *testing.T) {
	now := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	a.c.Cfg.WeeklyAt = "05:30"
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W48"), weeklyRun("2026-W50"))
	a.ov = nil
	finishReportLedger(a, "2026-W50")
	seedDailyBackoff(a, triedKey("weekly", "2026-W49"), 3, now.Add(time.Hour))
	seedWeekDailyRuns(t, a, "2026-W51", "")
	calls := capturePasses(a)
	a.tick(context.Background())
	if len(*calls) != 1 || (*calls)[0] != "weekly 2026-W51" {
		t.Fatalf("calls=%v, want progress to W51 without retrying failed W49", *calls)
	}
}

func TestWeeklyReportWithWeeklyAtOffAndHighPressure(t *testing.T) {
	for _, high := range []bool{false, true} {
		t.Run(map[bool]string{false: "weekly_at_off", true: "high_pressure"}[high], func(t *testing.T) {
			a, pid, _ := overviewApp(t)
			h := &notifyHub{}
			a.hubAPI = h
			a.hubLoc = time.UTC
			a.c.OnPublish = nil
			a.c.Loc = time.UTC
			a.c.Live = &curate.Live{}
			a.c.Cfg.DailyAt, a.c.Cfg.WeeklyAt = "", "05:30"
			a.c.Cfg.FastMinutes = 0
			a.c.Cfg.BackfillDays = 0
			a.c.Cfg.RerunRange = ""
			now := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
			a.c.Now = func() time.Time { return now }
			a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun("2026-W47"))
			seedDailyBackoff(a, triedKey("weekly", "2026-W48"), 1, now.Add(time.Hour))
			_ = a.ov.Update(func(s *overview.State) (bool, error) {
				s.Weeks["2026-W47"] = &overview.Run{Changed: []string{pid}}
				s.Months["2026-10"] = &overview.Run{}
				return true, nil
			})
			if !high {
				a.c.Cfg.WeeklyAt = ""
			} else {
				src := &switchPressure{}
				src.high.Store(true)
				a.c.Pressure = src
			}
			a.tick(context.Background())
			if len(h.sent) != 1 {
				t.Fatalf("high=%v reports=%d, want one", high, len(h.sent))
			}
		})
	}
}
