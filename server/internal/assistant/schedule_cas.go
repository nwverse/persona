package assistant

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/db"
)

// The schedule's half of the settings compare-and-swap (state_cas.go has the helpers it shares with the relay): the
// tasks, the run history and the failure notices are saved by row revision, and a conflict re-reads the row and
// replays only what this writer changed.

var errScheduleCASConflict = errors.New("schedule update kept conflicting")

func cloneTasks(in []Task) []Task {
	if in == nil {
		return []Task{}
	}
	out := cloneViaJSON(in)
	if out == nil {
		return []Task{}
	}
	return out
}

func cloneRuns(in []ScheduleRun) []ScheduleRun {
	if in == nil {
		return []ScheduleRun{}
	}
	out := cloneViaJSON(in)
	if out == nil {
		return []ScheduleRun{}
	}
	return out
}

func cloneFailureNoticeBook(in failureNoticeBook) failureNoticeBook {
	out := cloneViaJSON(in)
	out.init()
	return out
}

// mergeTasksDelta replays the diff (base -> target) onto fresh without clobbering unrelated tasks
// added, edited, or deleted by another writer.
func mergeTasksDelta(base, target, fresh []Task) []Task {
	baseByID := make(map[string]Task, len(base))
	for _, t := range base {
		baseByID[t.ID] = t
	}
	targetByID := make(map[string]Task, len(target))
	for _, t := range target {
		targetByID[t.ID] = t
	}
	deleted := map[string]bool{}
	for id := range baseByID {
		if _, ok := targetByID[id]; !ok {
			deleted[id] = true
		}
	}
	out := make([]Task, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, ft := range fresh {
		if deleted[ft.ID] {
			continue
		}
		seen[ft.ID] = true
		bt, hadBase := baseByID[ft.ID]
		tt, hasTarget := targetByID[ft.ID]
		switch {
		case hasTarget && hadBase && !settingJSONEqual(bt, tt):
			if settingJSONEqual(bt, ft) {
				out = append(out, tt)
			} else {
				merged := mergeJSONObject(bt, tt, ft)
				// Never regress LastRun/status markers backwards if another writer already recorded a newer run.
				if ft.LastRun.After(merged.LastRun) {
					merged.LastRun = ft.LastRun
					merged.StatusRun = ft.StatusRun
					merged.LastStatus = ft.LastStatus
					merged.LastError = ft.LastError
					if ft.LastSessionID != "" {
						merged.LastSessionID = ft.LastSessionID
					}
				}
				out = append(out, merged)
			}
		case hasTarget && !hadBase:
			out = append(out, tt)
		default:
			out = append(out, ft)
		}
	}
	for _, tt := range target {
		if _, hadBase := baseByID[tt.ID]; !hadBase && !seen[tt.ID] {
			out = append(out, tt)
			seen[tt.ID] = true
		}
	}
	return out
}

// mergeRunsDelta replays newly added and modified ScheduleRun entries from (base -> target) onto fresh
// and trims according to tasks, preserving runs recorded concurrently by another writer.
func mergeRunsDelta(base, target, fresh []ScheduleRun, tasks []Task) []ScheduleRun {
	baseByID := make(map[string]ScheduleRun, len(base))
	for _, r := range base {
		baseByID[r.ID] = r
	}
	targetByID := make(map[string]ScheduleRun, len(target))
	for _, r := range target {
		targetByID[r.ID] = r
	}
	out := make([]ScheduleRun, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, fr := range fresh {
		seen[fr.ID] = true
		br, hadBase := baseByID[fr.ID]
		tr, hasTarget := targetByID[fr.ID]
		if hasTarget && hadBase && !settingJSONEqual(br, tr) {
			if settingJSONEqual(br, fr) {
				out = append(out, tr)
			} else {
				out = append(out, mergeJSONObject(br, tr, fr))
			}
			continue
		}
		out = append(out, fr)
	}
	for _, tr := range target {
		if _, hadBase := baseByID[tr.ID]; !hadBase && !seen[tr.ID] {
			out = append(out, tr)
			seen[tr.ID] = true
		}
	}
	return trimRuns(out, tasks)
}

func mergeFailureNoticeBookDelta(base, target, fresh failureNoticeBook) failureNoticeBook {
	out := failureNoticeBook{
		Sequences: mergeMapDelta(base.Sequences, target.Sequences, fresh.Sequences),
		Outcomes:  mergeMapDelta(base.Outcomes, target.Outcomes, fresh.Outcomes),
		Settled:   mergeMapDelta(base.Settled, target.Settled, fresh.Settled),
	}
	out.init()
	return out
}

// saveRunsLocked persists sc.runs using row-revision CAS with conflict re-read and replay when supported.
// Caller must hold sc.mu.
func (s *Service) saveRunsLocked(ctx context.Context, sc *schedule) error {
	st := s.store()
	if st == nil {
		return nil
	}
	cas, ok := st.(settingRevisionCAS)
	if !ok {
		err := st.PutSetting(ctx, runsKey, sc.runs)
		s.observeStoreWriteErr(err)
		return err
	}
	base := sc.persistedRuns
	target := cloneRuns(sc.runs)
	cur := target
	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, runsKey, sc.runsRev, cur)
		if err != nil {
			s.observeStoreWriteErr(err)
			return err
		}
		if saved {
			sc.runsRev = newRev
			sc.runs = cur
			sc.persistedRuns = cloneRuns(cur)
			return nil
		}
		var fresh []ScheduleRun
		freshRev, _, err := cas.SettingWithRevision(ctx, runsKey, &fresh)
		if err != nil {
			return err
		}
		cur = mergeRunsDelta(base, target, fresh, sc.tasks)
		sc.runsRev = freshRev
	}
	return errScheduleCASConflict
}

func wrapScheduleSaveErr(err error) error {
	if errors.Is(err, db.ErrWriterLeaseLost) {
		return errors.Join(errScheduleSave, err)
	}
	return errScheduleSave
}

// saveTasksAndRunsCASLocked persists tasks (and optionally addedRuns atomically) via row-revision CAS,
// re-reading and replaying the diff on revision conflict. Caller must hold sc.mu.
func (s *Service) saveTasksAndRunsCASLocked(ctx context.Context, sc *schedule, cas settingRevisionCAS, tasks []Task, addedRuns []ScheduleRun) error {
	baseTasks := sc.persistedTasks
	targetTasks := cloneTasks(tasks)
	curTasks := targetTasks
	if len(addedRuns) > 0 {
		batch, ok := cas.(settingBatchRevisionCAS)
		if !ok {
			return errScheduleSave
		}
		baseRuns := sc.persistedRuns
		targetRuns := trimRuns(append(slices.Clone(sc.runs), addedRuns...), curTasks)
		curRuns := cloneRuns(targetRuns)
		for range maxSettingCASAttempts {
			revs, saved, err := batch.CompareSettingsRevisions(ctx,
				map[string]int64{tasksKey: sc.tasksRev, runsKey: sc.runsRev},
				map[string]any{tasksKey: curTasks, runsKey: curRuns})
			if err != nil {
				s.observeStoreWriteErr(err)
				s.logf("save tasks and intentional skips: %v", err)
				return wrapScheduleSaveErr(err)
			}
			if saved {
				sc.tasksRev = revs[tasksKey]
				sc.runsRev = revs[runsKey]
				sc.tasks = curTasks
				sc.persistedTasks = cloneTasks(curTasks)
				sc.runs = curRuns
				sc.persistedRuns = cloneRuns(curRuns)
				return nil
			}
			var freshTasks []Task
			freshTasksRev, _, err := cas.SettingWithRevision(ctx, tasksKey, &freshTasks)
			if err != nil {
				s.logf("reload tasks after conflict: %v", err)
				return errScheduleSave
			}
			var freshRuns []ScheduleRun
			freshRunsRev, _, err := cas.SettingWithRevision(ctx, runsKey, &freshRuns)
			if err != nil {
				s.logf("reload schedule runs after conflict: %v", err)
				return errScheduleSave
			}
			curTasks = mergeTasksDelta(baseTasks, targetTasks, freshTasks)
			curRuns = mergeRunsDelta(baseRuns, targetRuns, freshRuns, curTasks)
			sc.tasksRev = freshTasksRev
			sc.runsRev = freshRunsRev
		}
		return errScheduleSave
	}

	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, tasksKey, sc.tasksRev, curTasks)
		if err != nil {
			s.observeStoreWriteErr(err)
			s.logf("save tasks: %v", err)
			return wrapScheduleSaveErr(err)
		}
		if saved {
			sc.tasksRev = newRev
			sc.tasks = curTasks
			sc.persistedTasks = cloneTasks(curTasks)
			return nil
		}
		var freshTasks []Task
		freshRev, _, err := cas.SettingWithRevision(ctx, tasksKey, &freshTasks)
		if err != nil {
			s.logf("reload tasks after conflict: %v", err)
			return errScheduleSave
		}
		curTasks = mergeTasksDelta(baseTasks, targetTasks, freshTasks)
		sc.tasksRev = freshRev
	}
	return errScheduleSave
}
