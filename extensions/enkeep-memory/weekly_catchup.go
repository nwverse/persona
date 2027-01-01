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

func (a *app) rerunTickDays(today string) (run, all, forced []string, ok bool) {
	if !a.c.St.TryLock() {
		return nil, nil, nil, false
	}
	all = a.c.RerunPlan()
	forced = slices.Clone(a.c.St.S.ForceReruns)
	a.c.St.Unlock()
	for i, day := range all {
		if day >= today {
			all = all[:i]
			break
		}
	}
	for _, day := range forced {
		if day < today && !a.attempted(day) {
			run = append(run, day)
		}
	}
	for _, day := range all {
		if !a.reran(day) && !a.attempted(day) {
			run = append(run, day)
		}
	}
	return run, all, forced, true
}

type dailyGapPlan struct {
	waiting  []string
	inactive []string
}

// dailyGapPlan finds never-started days after the first known daily run; existing owners keep theirs.
func (a *app) dailyGapPlan(now time.Time, withOld, waitForLock bool) dailyGapPlan {
	var out dailyGapPlan
	if _, enabled := curate.ParseScheduleTime(a.c.Config().DailyAt, now, a.c.Loc); !enabled {
		return out
	}
	today := now.Format("2006-01-02")
	todayDay, _ := time.Parse("2006-01-02", today)
	configured := a.c.Config().RerunDays()
	owned := slices.Concat(a.pendingUnfinishedDailyDays(now), a.owedDays())
	claimed := map[string]bool{}
	done := map[string]bool{}
	first := today
	readState := func(s *store.State) {
		manual := curate.RerunPlanDays(configured, s.RerunQueue)
		for _, day := range slices.Concat(manual, s.ForceReruns, owned) {
			claimed[day] = true
		}
		for _, r := range s.Runs {
			if r == nil || r.Kind != "daily" || r.Period >= today {
				continue
			}
			if _, ok := a.validDailyFinishLocked(r, r.Period); !ok {
				continue
			}
			done[r.Period] = true
			first = min(first, r.Period)
		}
	}
	if waitForLock {
		a.c.St.Lock()
		readState(a.c.St.S)
		a.c.St.Unlock()
	} else if !a.withStateNonBlocking(readState) {
		return out
	}
	if first == today {
		return out
	}
	firstDay, _ := time.Parse("2006-01-02", first)
	cutoff := todayDay.AddDate(0, 0, -curate.DefaultUnfinishedDailyMaxAgeDays)
	yesterday := todayDay.AddDate(0, 0, -1)
	missing := func(day string) bool {
		return !done[day] && !claimed[day]
	}
	if withOld && firstDay.Before(cutoff) {
		for d := firstDay; d.Before(cutoff); d = d.AddDate(0, 0, 1) {
			if day := d.Format("2006-01-02"); missing(day) {
				out.inactive = append(out.inactive, day)
			}
		}
	}
	if firstDay.Before(cutoff) {
		firstDay = cutoff
	}
	for d := firstDay; d.Before(yesterday); d = d.AddDate(0, 0, 1) {
		day := d.Format("2006-01-02")
		if !missing(day) {
			continue
		}
		days := &out.waiting
		if _, failures, _ := a.dailyBackoffUntil(day); failures >= len(dailyBackoffSchedule) {
			days = &out.inactive
		}
		*days = append(*days, day)
	}
	return out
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
