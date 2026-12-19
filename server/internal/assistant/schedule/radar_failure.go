package schedule

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule/radarview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// RadarFailure is the contract-shaped unresolved-failure record.
type RadarFailure = assistantwire.ScheduleRadarFailure

// RadarAck is a durable explicit supervisor acknowledgement.
type RadarAck = assistantwire.ScheduleRadarAck

// RadarTodo and RadarLinks are contract-shaped rendering inputs.
type RadarTodo = assistantwire.ScheduleRadarTodo
type RadarLinks = assistantwire.ScheduleRadarLinks

const RadarAlertFailure, RadarAlertMissed = assistantwire.RadarAlertFailure, assistantwire.RadarAlertMissed

// RadarObservations renders failures and missed occurrences as failed job rows.
func RadarObservations(failures []RadarFailure, todo func(string) (RadarTodo, bool), links RadarLinks) []prompts.MatterObservation {
	return radarview.Observations(failures, todo, links)
}

// UnresolvedFailures selects failed scheduled occurrences that still need
// supervision. A later success for the same task or linked to the same to-do
// clears the failure; a newer unresolved occurrence means an automatic retry
// or the next run is still active. Disabled, completed, manual and not-ready
// occurrences are expected or owned elsewhere and are excluded.
func UnresolvedFailures(tasks []Task, runs []ScheduleRun, since time.Time) []RadarFailure {
	byID := make(map[string]Task, len(tasks))
	for _, task := range tasks {
		byID[task.ID] = task
	}
	missed := missedRuns(runs, since)
	type aggregate struct {
		failure RadarFailure
		latest  time.Time
		index   int
	}
	groups := make(map[string]*aggregate)
	for i, run := range missed {
		if run.NotReady || run.Ended {
			continue
		}
		task := byID[run.RefID]
		if task.ID == "" || run.Status == RunSkipped {
			continue // deleted task or a skipped occurrence has no failure to own
		}
		if !task.Enabled && !task.Done() {
			// A disabled recurring routine was stopped on purpose. A one-off
			// follow-up disables itself when its run starts, so Done() does
			// not make its failed outcome expected.
			continue
		}
		at := run.At
		if at.IsZero() {
			at = run.Of
		}
		if radarview.Acknowledged(task.RadarFailureAck, at) {
			continue
		}
		todoID := runTodoID(run)
		if todoID == "" {
			todoID = strings.TrimSpace(task.TodoID)
		}
		if laterTodoSuccess(runs, todoID, run) {
			continue
		}
		if newerAttemptRunning(runs, run) {
			continue
		}
		key := run.RefID
		if key == "" {
			key = run.ID
		}
		g := groups[key]
		if g == nil {
			title := strings.TrimSpace(task.Title)
			if title == "" {
				title = strings.TrimSpace(run.Title)
			}
			owner := strings.TrimSpace(task.SessionID)
			machine := task.MachineID
			if owner == "" {
				owner = cmp.Or(run.OriginSessionID, run.SessionID)
				machine = cmp.Or(run.OriginMachineID, run.MachineID)
			}
			g = &aggregate{failure: RadarFailure{
				TaskID: assistantwire.RadarTaskID(run.RefID), TodoID: assistantwire.RadarTodoID(todoID),
				Title: title, Owner: owner, MachineID: assistantwire.RadarMachineID(machine), Kind: RadarAlertFailure,
				Reason: FailureReason(run.Error), At: at,
			}}
			groups[key] = g
		}
		g.failure.Count++
		if at.After(g.latest) || at.Equal(g.latest) && i > g.index {
			g.latest = at
			g.index = i
			g.failure.At = at
			g.failure.Reason = FailureReason(run.Error)
			g.failure.TodoID = assistantwire.RadarTodoID(todoID)
		}
	}
	out := make([]RadarFailure, 0, len(groups))
	for _, g := range groups {
		out = append(out, g.failure)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].TaskID < out[j].TaskID
		}
		return out[i].At.After(out[j].At)
	})
	return out
}

// NextRunOwned reports whether the scheduler still owns a deferred run for
// this task and no unresolved failed occurrence contradicts that next step.
func NextRunOwned(t Task, runs []ScheduleRun, now time.Time, loc *time.Location) bool {
	return t.NextRunActive(now, loc, true) && !slices.ContainsFunc(UnresolvedFailures([]Task{t}, runs, time.Time{}),
		func(failure RadarFailure) bool { return string(failure.TaskID) == t.ID })
}

func runTodoID(run ScheduleRun) string {
	progress := ""
	if run.TodoProgress != nil {
		progress = run.TodoProgress.TodoID
	}
	return strings.TrimSpace(cmp.Or(run.TodoID, progress))
}

func laterTodoSuccess(runs []ScheduleRun, todoID string, failed ScheduleRun) bool {
	failedIndex := slices.IndexFunc(runs, func(run ScheduleRun) bool { return run.ID == failed.ID && run.RefID == failed.RefID })
	for j, run := range runs {
		if run.Status != RunOK || run.Phase.Unresolved() {
			continue
		}
		if run.RefID != failed.RefID && (todoID == "" || runTodoID(run) != todoID) {
			continue
		}
		if run.At.After(failed.At) || run.At.Equal(failed.At) && j > failedIndex {
			return true
		}
	}
	return false
}

func newerAttemptRunning(runs []ScheduleRun, failed ScheduleRun) bool {
	for _, run := range runs {
		if run.RefID != failed.RefID || !run.Phase.Unresolved() {
			continue
		}
		if run.At.After(failed.At) || run.At.Equal(failed.At) && run.ID != failed.ID {
			return true
		}
	}
	return false
}

// FailureReason maps raw provider and launcher errors to a stable, safe class.
func FailureReason(errorText string) string { return radarview.FailureReason(errorText) }
