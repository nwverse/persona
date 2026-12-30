package book

import (
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	todoproj "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/wireids"
)

// PlanTaskCleanState reports whether a plan task's stored error is clean for display.
type PlanTaskCleanState struct {
	ClosedClean bool
	OpenClean   bool
}

// PlanTaskCleanStates projects error-clearing eligibility for the given todo ids.
func PlanTaskCleanStates(rows map[string]*Todo, ids []string) map[string]PlanTaskCleanState {
	out := make(map[string]PlanTaskCleanState, len(ids))
	for _, id := range ids {
		row := rows[id]
		if row == nil {
			continue
		}
		state := PlanTaskCleanState{ClosedClean: row.DoneAt != nil && !row.FailedStart()}
		if row.DoneAt == nil && row.StartError == "" &&
			(todoHasStartedAgent(*row) || row.Supervision != nil &&
				(row.Supervision.StateOf(*row) == ReviewParked || row.Supervision.StateOf(*row) == ReviewNeedsUser)) {
			state.OpenClean = true
		}
		out[id] = state
	}
	return out
}

// LineageStepFromRow projects one lineage step from a hot or cold row.
func LineageStepFromRow(id string, row *Todo) (LineageStep, bool) {
	if row == nil {
		return LineageStep{}, false
	}
	step := LineageStep{TodoID: id, Title: row.Title, Started: row.CreatedAt}
	latest := records.LatestWorker(row.Agents, func(agent TodoAgent) (string, time.Time) {
		return agent.Source, agent.LinkedAt
	})
	if latest != nil {
		step.Agent, step.Machine, step.Session = latest.Agent, latest.MachineID, latest.SessionID
	}
	if row.DoneAt != nil {
		ended := *row.DoneAt
		step.Ended = &ended
		step.Why = firstNonEmpty(row.StartError, row.CancelledReason, row.DoneReason)
	}
	return step, true
}

// CardTodos returns copied rows referenced by todo or plan ids.
func CardTodos(rows map[string]*Todo, todoRefs, planRefs map[string]bool) map[string]Todo {
	out := map[string]Todo{}
	for id, row := range rows {
		if row == nil {
			continue
		}
		if todoRefs[id] || planRefs[row.PlanID] {
			out[id] = CopyTodo(row)
		}
	}
	return out
}

// ColdInventory reports whether window/history can supply cold details.
func ColdInventory(windowEnabled, historyHasCold bool) bool {
	return windowEnabled || historyHasCold
}

// ColdHistory answers whether a row is only in cold history.
type ColdHistory interface {
	Cold(id string) bool
}

// BriefIsCold reports whether id is in cold history.
func BriefIsCold(history ColdHistory, id string) bool {
	return history != nil && history.Cold(id)
}

// ResolveBlockerTargets fills blocker labels and statuses from rows.
func ResolveBlockerTargets(rows map[string]*Todo, targets map[wireids.TodoID]todoproj.BlockerTodo, fallback string) {
	taskview.ResolveBlockerTargets(targets, fallback, func(id string) (bool, string, bool, bool) {
		row := rows[id]
		if row != nil {
			return true, row.Title, row.Cancelled(), row.ClosedForGood()
		}
		return false, "", false, false
	})
}

// PrerequisiteTaskInput is the plan-task data needed to collect prerequisite ids.
type PrerequisiteTaskInput struct {
	ID               string
	TodoID           string
	Title            string
	ReservedTodoID   string
	After            []string
	QueueKey         string
	QueueBlockers    []string
	AllowAllQueue    bool
	RequestGateQueue bool
}

// PrerequisiteInputs collects prerequisite ids and row snapshots.
type PrerequisiteInputs struct {
	IDsByTask    [][]wireids.TodoID
	TodoIDs      []string
	Targets      map[wireids.TodoID]todoproj.BlockerTodo
	Siblings     map[wireids.TodoID]string
	TodosByIndex []Todo
}

// CollectPrerequisiteInputs gathers task prerequisite facts and current rows.
func CollectPrerequisiteInputs(rows map[string]*Todo, tasks []PrerequisiteTaskInput) PrerequisiteInputs {
	todosByIndex := make([]Todo, len(tasks))
	result := PrerequisiteInputs{TodosByIndex: todosByIndex}
	idsByTask, todoIDs, targets, siblings := taskview.CollectPlanPrerequisiteIDs(len(tasks),
		func(i int) (string, string, string, string, []string, []string, bool, []string) {
			task := tasks[i]
			selfID := firstNonEmpty(task.ID, task.TodoID)
			if selfID != "" {
				if row := rows[selfID]; row != nil {
					todosByIndex[i] = CopyTodo(row)
				}
			}
			return selfID, task.TodoID, task.Title, task.ReservedTodoID, task.After,
				todosByIndex[i].After, task.RequestGateQueue, task.QueueBlockers
		}, func(id string) bool { return rows[id] != nil })
	result.IDsByTask = idsByTask
	result.TodoIDs = todoIDs
	result.Targets = targets
	result.Siblings = siblings
	return result
}

func todoHasStartedAgent(row Todo) bool {
	for _, agent := range row.Agents {
		if agent.StartError == "" && agent.SessionID != "" {
			return true
		}
	}
	return false
}
