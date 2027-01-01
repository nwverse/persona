package main

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func (a *app) latestCompletedWeek() string {
	week := ""
	a.withStateNonBlocking(func(s *store.State) {
		for _, r := range s.Runs {
			if r != nil && r.Kind == "weekly" && r.Finished != "" && !r.DryRun && r.Period > week {
				week = r.Period
			}
		}
	})
	if cp, err := curate.LoadWeeklyCheckpoint(a.c.St.Dir); err == nil && cp != nil && cp.Week >= week &&
		(!cp.HasCompleted(curate.StageS11AutoApplyFinalize) || !cp.HasCompleted(curate.StageS12SynthPostWeekly)) {
		return cp.Week
	}
	return week
}
func nextWeek(week string) (string, time.Time, bool) {
	days, err := curate.WeekDays(week)
	if err != nil {
		return "", time.Time{}, false
	}
	sunday, err := time.Parse("2006-01-02", days[6])
	if err != nil {
		return "", time.Time{}, false
	}
	monday := sunday.AddDate(0, 0, 1)
	return curate.ISOWeek(monday.Format("2006-01-02")), monday, true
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
			return false, nil
		}
		missing = append(missing, day)
	}
	return true, missing
}
