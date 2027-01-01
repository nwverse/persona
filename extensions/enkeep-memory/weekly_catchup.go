package main

import (
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func validWeek(week string) bool {
	_, err := curate.WeekDays(week)
	return err == nil
}

func (a *app) latestCompletedWeek(lastWeek string) (string, bool) {
	week := ""
	ok := a.withStateNonBlocking(func(s *store.State) {
		for _, r := range s.Runs {
			if r == nil || r.Kind != "weekly" || r.Finished == "" || r.DryRun || !validWeek(r.Period) || r.Period > lastWeek {
				continue
			}
			if r.Period > week {
				week = r.Period
			}
		}
	})
	if !ok {
		return "", false
	}
	if cp, err := curate.LoadWeeklyCheckpoint(a.c.St.Dir); err == nil && cp != nil && validWeek(cp.Week) &&
		cp.Week <= lastWeek && cp.Week >= week &&
		(!cp.HasCompleted(curate.StageS11AutoApplyFinalize) || !cp.HasCompleted(curate.StageS12SynthPostWeekly)) {
		return cp.Week, true
	}
	return week, true
}

func nextWeek(week string) (string, time.Time) {
	days, err := curate.WeekDays(week)
	if err != nil {
		return "", time.Time{}
	}
	sunday, err := time.Parse("2006-01-02", days[6])
	if err != nil {
		return "", time.Time{}
	}
	monday := sunday.AddDate(0, 0, 1)
	return curate.ISOWeek(monday.Format("2006-01-02")), monday
}

type rerunTickDays struct {
	forced  []string
	planned []string
	all     []string
}

func (a *app) rerunTickDays(today string) (rerunTickDays, bool) {
	var out rerunTickDays
	if !a.c.St.TryLock() {
		return out, false
	}
	out.all = a.c.RerunPlan()
	out.forced = slices.Clone(a.c.St.S.ForceReruns)
	a.c.St.Unlock()
	for i, day := range out.all {
		if day >= today {
			out.all = out.all[:i]
			break
		}
	}
	forced := out.forced[:0]
	for _, day := range out.forced {
		if day < today && !a.attempted(day) {
			forced = append(forced, day)
		}
	}
	out.forced = forced
	for _, day := range out.all {
		if !a.reran(day) && !a.attempted(day) {
			out.planned = append(out.planned, day)
		}
	}
	return out, true
}

func (a *app) weeklyDaysReady(week string, waiting map[string]bool) (bool, []string) {
	days, err := curate.WeekDays(week)
	if err != nil {
		return false, nil
	}
	var missing []string
	for _, day := range days {
		if a.ran("daily", day) && !a.hasPendingDailyCheckpoint(day) {
			continue
		}
		if waiting[day] {
			_, failures, _ := a.dailyBackoffUntil(day)
			if failures < len(dailyBackoffSchedule) {
				return false, nil
			}
		}
		missing = append(missing, day)
	}
	return true, missing
}
