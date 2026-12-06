//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

func TestMissedRunsAcrossTodayBriefAndSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		runs []schedule.ScheduleRun
		want int
	}{
		{"automatic retry succeeds", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunOK}}, 0},
		{"manual retry succeeds", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunOK, Manual: true}}, 0},
		{"scheduled skip recovers", []schedule.ScheduleRun{{Status: schedule.RunSkipped}, {Status: schedule.RunOK}}, 0},
		{"manual busy skip then success", []schedule.ScheduleRun{{Status: schedule.RunSkipped, Manual: true}, {Status: schedule.RunOK}}, 0},
		{"manual failure alone", []schedule.ScheduleRun{{Status: schedule.RunFailed, Manual: true}}, 0},
		{"manual skip alone", []schedule.ScheduleRun{{Status: schedule.RunSkipped, Manual: true}}, 0},
		{"owner skip alone", []schedule.ScheduleRun{{Status: schedule.RunSkipped, OwnerSkipped: true}}, 0},
		{"owner skip after failure", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunSkipped, OwnerSkipped: true}}, 1},
		{"condition skip alone", []schedule.ScheduleRun{{Status: schedule.RunSkipped, ConditionSkipped: true}}, 0},
		{"condition skip after failure", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunSkipped, ConditionSkipped: true}}, 1},
		{"retry still fails", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {Status: schedule.RunFailed}}, 2},
		{"success before new failure", []schedule.ScheduleRun{{Status: schedule.RunOK}, {Status: schedule.RunFailed}}, 1},
		{"other task succeeds", []schedule.ScheduleRun{{Status: schedule.RunFailed}, {RefID: "other", Status: schedule.RunOK}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newBriefEnv(t)
			ctx := context.Background()
			now := e.clk.Now()
			loc := e.s.location(ctx)
			n := now.In(loc)
			since := time.Date(n.Year(), n.Month(), n.Day()-1, 18, 0, 0, 0, loc)
			sc := e.s.schedule().LoadSchedule(ctx)
			sc.Mu.Lock()
			for i, r := range tc.runs {
				if r.RefID == "" {
					r.RefID = "synthetic-task"
				}
				r.At = now.Add(-time.Hour + time.Duration(i)*3*time.Minute)
				sc.Runs = append(sc.Runs, r)
			}
			sc.Mu.Unlock()
			failed, total := e.s.todayFailures(ctx, "*", since, loc)
			if len(failed) != tc.want || total != tc.want {
				t.Fatalf("Today: %v, total %d, want %d", failed, total, tc.want)
			}
			_, _, _, _, misses, total := e.s.snapshotSchedule(ctx, loc, now)
			if len(misses) != tc.want || total != tc.want {
				t.Fatalf("snapshot: %v, total %d, want %d", misses, total, tc.want)
			}
			facts := e.s.briefFactsAt(ctx, now, "")
			if len(facts.Failed) != tc.want || facts.FailedTotal != tc.want {
				t.Fatalf("brief: %v, total %d, want %d", facts.Failed, facts.FailedTotal, tc.want)
			}
		})
	}
}

func TestMissedRunsTimeAndAppendOrder(t *testing.T) {
	since := time.Date(2026, 11, 8, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		runs []schedule.ScheduleRun
		want int
	}{
		{"at boundary", []schedule.ScheduleRun{{At: since, Status: schedule.RunFailed}}, 1},
		{"before boundary", []schedule.ScheduleRun{{At: since.Add(-time.Second), Status: schedule.RunFailed}}, 0},
		{"equal time later success", []schedule.ScheduleRun{{At: since, Status: schedule.RunFailed}, {At: since, Status: schedule.RunOK}}, 0},
		{"equal time earlier success", []schedule.ScheduleRun{{At: since, Status: schedule.RunOK}, {At: since, Status: schedule.RunFailed}}, 1},
		{"later start appended first", []schedule.ScheduleRun{{At: since.Add(time.Minute), Status: schedule.RunOK}, {At: since, Status: schedule.RunFailed}}, 0},
		{"earlier start appended last", []schedule.ScheduleRun{{At: since.Add(time.Minute), Status: schedule.RunFailed}, {At: since, Status: schedule.RunOK}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := &schedule.Schedule{Runs: tc.runs}
			sc.Mu.Lock()
			defer sc.Mu.Unlock()
			if got := sc.MissedRuns(since); len(got) != tc.want {
				t.Fatalf("missedRuns = %v, want %d", got, tc.want)
			}
		})
	}
}
