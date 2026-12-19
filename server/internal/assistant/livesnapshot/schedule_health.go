package livesnapshot

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/prompts"
)

// ScheduleReader is the scheduler's read-only projection.
type ScheduleReader interface {
	PeekSchedule(context.Context) ([]schedule.Task, []schedule.ScheduleRun, map[string]bool, error)
}

// TodoFacts is the contract-shaped linked-to-do evidence.
type TodoFacts = assistantwire.ScheduleRadarTodo

// ScheduleHealth adds unresolved scheduled-review failures to the matter
// inventory. A future next run does not erase an unresolved failure.
func ScheduleHealth(ctx context.Context, src ScheduleReader, now time.Time, web string,
	todo func(string) TodoFacts, name func(string) string) []prompts.MatterObservation {
	if src == nil {
		return nil
	}
	tasks, runs, sending, err := src.PeekSchedule(ctx)
	if err != nil {
		return nil
	}
	if held, ok := src.(interface{ RadarHeldTaskIDs() map[string]bool }); ok {
		for id := range held.RadarHeldTaskIDs() {
			if sending == nil {
				sending = make(map[string]bool)
			}
			sending[id] = true
		}
	}
	failures := schedule.UnresolvedFailures(tasks, runs, now.Add(-7*24*time.Hour))
	failures = append(failures, missedRoutineFailures(tasks, runs, sending, now)...)
	return schedule.RadarObservations(failures, func(id string) (schedule.RadarTodo, bool) {
		if todo == nil {
			return schedule.RadarTodo{}, false
		}
		t := todo(id)
		if t.ID == "" {
			return schedule.RadarTodo{}, false
		}
		return schedule.RadarTodo{ID: t.ID, Title: t.Title, Origin: t.Origin, Supervisor: t.Supervisor,
			Done: t.Done, FollowedUpAt: t.FollowedUpAt, ResumedAt: t.ResumedAt, ProgressAt: t.ProgressAt}, true
	}, schedule.RadarLinks{
		Todo:         func(id string) string { return deeplink.Web(web, deeplink.Todo(id)) },
		Conversation: func(_, id string) string { return deeplink.Web(web, deeplink.Conversation(id)) },
		Name:         name,
	})
}

// OwnedTodoIDs returns linked to-do IDs whose enabled next schedule still owns the next step and whose last failure
// has not gone unresolved. The stale-to-do sweep uses this positive evidence of a concrete next run.
func OwnedTodoIDs(tasks []schedule.Task, runs []schedule.ScheduleRun, now time.Time, loc *time.Location) map[string]bool {
	out := make(map[string]bool)
	for _, task := range tasks {
		if schedule.NextRunOwned(task, runs, now, loc) {
			out[task.TodoID] = true
		}
	}
	return out
}
