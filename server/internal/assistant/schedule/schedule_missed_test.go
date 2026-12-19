package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMissedRunsTimeAndAppendOrder(t *testing.T) {
	since := time.Date(2026, 11, 8, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		runs []ScheduleRun
		want int
	}{
		{"at boundary", []ScheduleRun{{At: since, Status: RunFailed}}, 1},
		{"before boundary", []ScheduleRun{{At: since.Add(-time.Second), Status: RunFailed}}, 0},
		{"equal time later success", []ScheduleRun{{At: since, Status: RunFailed}, {At: since, Status: RunOK}}, 0},
		{"equal time earlier success", []ScheduleRun{{At: since, Status: RunOK}, {At: since, Status: RunFailed}}, 1},
		{"later start appended first", []ScheduleRun{{At: since.Add(time.Minute), Status: RunOK}, {At: since, Status: RunFailed}}, 0},
		{"earlier start appended last", []ScheduleRun{{At: since.Add(time.Minute), Status: RunFailed}, {At: since, Status: RunOK}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := &Schedule{Runs: tc.runs}
			sc.Mu.Lock()
			defer sc.Mu.Unlock()
			if got := sc.MissedRuns(since); len(got) != tc.want {
				t.Fatalf("missedRuns = %v, want %d", got, tc.want)
			}
		})
	}
}

func TestNeverRunCalendarEvaluatesOccurrenceAfterArming(t *testing.T) {
	now := time.Date(2030, 1, 3, 12, 0, 0, 0, time.UTC)
	armed := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_first", Title: "First weekly review", Repeat: RepeatDaily, Time: "09:00",
		Enabled: true, ArmedAt: armed}
	checks := dueChecks{
		lang:      func() i18n.Lang { return i18n.En },
		blocked:   func(Task) bool { return false },
		backoff:   func(Task) (bool, bool) { return false, false },
		busy:      func(*Task, map[string]time.Time) bool { return false },
		ownerHold: func(Task, time.Time) time.Duration { return 0 },
		retire:    func(Task) bool { return true },
	}
	sc := &Schedule{Tasks: []Task{task}}
	batch := sc.planDue(now, time.UTC, checks)
	if len(batch.due) != 0 || len(batch.skipped) != 1 {
		t.Fatalf("due=%d skipped=%d, want one recorded missed first occurrence", len(batch.due), len(batch.skipped))
	}
	wantDue := time.Date(2030, 1, 3, 9, 0, 0, 0, time.UTC)
	if got := batch.skipped[0]; got.Status != RunSkipped || !got.Due.Equal(wantDue) {
		t.Fatalf("skipped=%+v, want due %s", got, wantDue)
	}
}

func TestNeverRunCalendarStillDispatchesWithinGrace(t *testing.T) {
	now := time.Date(2030, 1, 3, 9, 10, 0, 0, time.UTC)
	armed := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_first", Title: "First daily review", Repeat: RepeatDaily, Time: "09:00",
		Enabled: true, ArmedAt: armed}
	checks := dueChecks{
		lang:      func() i18n.Lang { return i18n.En },
		blocked:   func(Task) bool { return false },
		backoff:   func(Task) (bool, bool) { return false, false },
		busy:      func(*Task, map[string]time.Time) bool { return false },
		ownerHold: func(Task, time.Time) time.Duration { return 0 },
		retire:    func(Task) bool { return true },
	}
	sc := &Schedule{Tasks: []Task{task}}
	batch := sc.planDue(now, time.UTC, checks)
	if len(batch.due) != 1 || len(batch.skipped) != 0 {
		t.Fatalf("due=%d skipped=%d, want the first occurrence to run", len(batch.due), len(batch.skipped))
	}
}

func TestNeverRunWeeklyAfterLongArmingClampsToLookback(t *testing.T) {
	armed := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC) // more than 36h before either probe
	for _, tc := range []struct {
		name      string
		now       time.Time
		wantDue   int
		wantSkip  int
		wantDueAt time.Time
	}{
		{"late but inside grace", time.Date(2030, 1, 7, 9, 10, 0, 0, time.UTC), 1, 0, time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)},
		{"outside grace records skip", time.Date(2030, 1, 7, 12, 0, 0, 0, time.UTC), 0, 1, time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := Task{ID: "routine_weekly_first", Title: "First weekly review", Repeat: RepeatCron,
				Cron: "0 9 * * 1", Enabled: true, ArmedAt: armed}
			checks := dueChecks{
				lang:      func() i18n.Lang { return i18n.En },
				blocked:   func(Task) bool { return false },
				backoff:   func(Task) (bool, bool) { return false, false },
				busy:      func(*Task, map[string]time.Time) bool { return false },
				ownerHold: func(Task, time.Time) time.Duration { return 0 },
				retire:    func(Task) bool { return true },
			}
			sc := &Schedule{Tasks: []Task{task}}
			batch := sc.planDue(tc.now, time.UTC, checks)
			if len(batch.due) != tc.wantDue || len(batch.skipped) != tc.wantSkip {
				t.Fatalf("due=%d skipped=%d, want due=%d skipped=%d", len(batch.due), len(batch.skipped), tc.wantDue, tc.wantSkip)
			}
			if tc.wantSkip == 1 && !batch.skipped[0].Due.Equal(tc.wantDueAt) {
				t.Fatalf("skip due=%s, want %s", batch.skipped[0].Due, tc.wantDueAt)
			}
		})
	}
}
