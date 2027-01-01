package main

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func validWeek(week string) bool {
	_, err := curate.WeekDays(week)
	return err == nil
}

func (a *app) latestCompletedWeek() (string, string, bool) {
	week, previous := "", ""
	ok := a.withStateNonBlocking(func(s *store.State) {
		for _, r := range s.Runs {
			if r == nil || r.Kind != "weekly" || r.Finished == "" || r.DryRun || !validWeek(r.Period) {
				continue
			}
			if r.Period > week {
				previous, week = week, r.Period
			} else if r.Period < week && r.Period > previous {
				previous = r.Period
			}
		}
	})
	if !ok {
		return "", "", false
	}
	if cp, err := curate.LoadWeeklyCheckpoint(a.c.St.Dir); err == nil && cp != nil && validWeek(cp.Week) && cp.Week >= week &&
		(!cp.HasCompleted(curate.StageS11AutoApplyFinalize) || !cp.HasCompleted(curate.StageS12SynthPostWeekly)) {
		return cp.Week, previous, true
	}
	return week, previous, true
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
