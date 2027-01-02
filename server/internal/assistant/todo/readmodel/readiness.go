package readmodel

import (
	"context"
	"fmt"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/queuedplans"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// targets are the to-dos a read names as somebody's blocker, with their titles and statuses once resolved.
type targets = map[wireids.TodoID]projection.BlockerTodo

// displays are the rows' canonical states, nil where the store keeps none.
func (r *Reader) displays(ctx context.Context, list []ListedTodo, now time.Time) (map[string]assistantwire.TodoDisplayState, error) {
	if r.states == nil || len(list) == 0 {
		return nil, nil
	}
	inputs, _ := todolist.InputsFromContext(ctx)
	cutoff := now.Add(-records.ResidentAge)
	return statestore.ListDisplays(len(list), now, func(i int) (string, *db.TodoTerminalHeader, bool) {
		row := &list[i]
		return row.ID, row.Terminal, row.Historical != nil && row.ClosedForGood() && row.DoneAt.Before(cutoff)
	}, func(ids []string) (map[string]db.TodoStateRow, error) {
		return r.book.DisplayStates(ctx, ids, r.states)
	}, func(row db.TodoStateRow) {
		if inputs != nil && row.Legacy.SomedayUntil != nil {
			inputs.Deadline(*row.Legacy.SomedayUntil)
		}
	})
}

// ActiveBlockers gives each open row the stored blockers and prerequisites it waits for, for a reader that wants no
// view: it reads no state and no start queue.
func (r *Reader) ActiveBlockers(ctx context.Context, list []ListedTodo, req Request) {
	r.readiness(ctx, list, nil, &req, false, rowIDs(list))
}

// Waits gives each open row what it waits for, its blockers, prerequisites and place in the start queue, and answers
// the rows' canonical states. The two errors are apart: a failed state read or start queue still leaves the rest.
func (r *Reader) Waits(ctx context.Context, list []ListedTodo, req Request, now time.Time) (states map[string]assistantwire.TodoDisplayState, stateErr, startErr error) {
	states, stateErr = r.displays(ctx, list, now)
	ids := rowIDs(list)
	r.readiness(ctx, list, states, &req, false, ids)
	return states, stateErr, r.startWaits(ctx, list, states, now, false, ids)
}

func (r *Reader) startWaits(ctx context.Context, rows []ListedTodo, states map[string]assistantwire.TodoDisplayState, now time.Time, bounded bool, queueIDs []string) error {
	queueKey := queuedplans.ReadKey(bounded, queueIDs)
	for i := range rows {
		row := &rows[i]
		state := states[row.ID].ExecutionState
		if !todobook.TodoWaitsForStart(row.Todo, now) || state != "" && state != "queued" && state != "idle" {
			continue
		}
		task, err := r.host.Queued(ctx, row.Todo, bounded, queueIDs, queueKey)
		if err != nil {
			todolist.RejectInput(ctx)
			return fmt.Errorf("read start wait for todo %s: %w", row.ID, err)
		}
		if task == nil || task.queue == nil || task.queue.claimed || !todobook.TodoWaitsForStart(row.Todo, task.queue.queuedAt) {
			continue
		}
		row.StartWaiting = task.queue.reconnect
		row.startWait = &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent,
			Reason: task.queue.reason, Since: task.queue.queuedAt}
	}
	return nil
}

// readiness gives each open row its blockers, waits and prerequisites, from the stored edges where the store keeps
// them, else from the to-dos' own lists and their plans. It answers the to-dos they name.
func (r *Reader) readiness(ctx context.Context, list []ListedTodo, states map[string]assistantwire.TodoDisplayState, req *Request, bounded bool, queueIDs []string) targets {
	if r.blockers != nil {
		return r.storedReadiness(ctx, list, states, req)
	}
	return r.fallbackReadiness(ctx, list, req, bounded, queueIDs)
}

func (r *Reader) storedReadiness(ctx context.Context, list []ListedTodo, states map[string]assistantwire.TodoDisplayState, req *Request) targets {
	ids := make([]string, 0, len(list))
	named := make(targets)
	for i := range list {
		row := &list[i]
		row.ActiveBlockers, row.readinessWaits, row.Prerequisites = []assistantwire.TodoActiveBlocker{}, nil, nil
		row.PlanningAfter, row.BlockerReadFailed = row.After, false
		if !row.open() {
			continue
		}
		ids = append(ids, row.ID)
		if id := parkedBlocker(row.Todo); id != "" {
			named[id] = projection.BlockerTodo{}
		}
		if id := projection.WaitTodoTarget(states[row.ID]); id != "" {
			named[id] = projection.BlockerTodo{}
		}
	}
	if len(ids) == 0 {
		return named
	}
	edges, err := r.blockers.ListTodoReadinessBlockers(ctx, ids)
	if err != nil {
		todolist.RejectInput(ctx)
		r.host.Logf("todo projection: read prerequisites: %v", err)
		for i := range list {
			if row := &list[i]; row.open() {
				row.BlockerReadFailed = true
				row.readinessWaits = []assistantwire.TodoWait{checkingPrerequisites(req.Lang)}
			}
		}
		return r.ResolveBlockers(ctx, named, *req)
	}
	active, after := taskapp.IndexPrerequisites(edges)
	for _, blockers := range active {
		for _, edge := range blockers {
			if id := taskview.BlockerTodoID(edge.Kind, edge.TargetRef); id != "" {
				named[id] = projection.BlockerTodo{}
			}
		}
	}
	edgeStates, edgeRefs, cancelled := doneEdges(edges)
	prereqIDs, missing := prerequisiteIDs(list, edgeRefs, cancelled, named)
	for id := range missing {
		named[id] = projection.BlockerTodo{}
	}
	r.ResolveBlockers(ctx, named, *req)
	for i := range list {
		row := &list[i]
		if !row.open() {
			continue
		}
		row.PlanningAfter = after[row.ID]
		row.waitFor(active[row.ID], nil, named, true)
		if len(prereqIDs) > i {
			row.Prerequisites = r.prerequisites(ctx, row.Todo, prereqIDs[i], named, edgeStates[row.ID], row.PrerequisiteBlockers, nil, "", req)
		}
	}
	return named
}

func (r *Reader) fallbackReadiness(ctx context.Context, list []ListedTodo, req *Request, bounded bool, queueIDs []string) targets {
	type candidate struct {
		index     int
		task      *PlanItem
		needsPlan bool
		after     []string
		err       error
	}
	plans := make(map[string]*Plan)
	known := make(map[string]bool)
	for i := range list {
		if list[i].cachedPlanKnown {
			plans[list[i].PlanID], known[list[i].PlanID] = list[i].cachedPlan, true
		}
	}
	var candidates []candidate
	queueKey := queuedplans.ReadKey(bounded, queueIDs)
	for i := range list {
		row := &list[i]
		row.ActiveBlockers, row.readinessWaits, row.Prerequisites = nil, nil, nil
		row.PlanningAfter, row.BlockerReadFailed = row.After, false
		if !row.open() {
			continue
		}
		c := candidate{index: i}
		if !todobook.TodoHasActiveAgent(row.Todo) {
			c.task, c.err = r.host.Queued(ctx, row.Todo, bounded, queueIDs, queueKey)
			if c.task == nil && bounded {
				c.task = &PlanItem{}
			}
			c.needsPlan = c.task == nil && c.err == nil && row.PlanID != ""
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		r.fallbackPrerequisites(ctx, list, nil, req)
		return nil
	}
	var missing []string
	for _, c := range candidates {
		if id := list[c.index].PlanID; c.needsPlan && !known[id] {
			known[id] = true
			missing = append(missing, id)
		}
	}
	read, planErr := r.host.Plans(ctx, missing)
	if planErr == nil {
		for id, plan := range read {
			plans[id] = plan
		}
	}
	named := make(targets)
	for i := range candidates {
		c := &candidates[i]
		row := &list[c.index]
		if c.needsPlan {
			c.err = planErr
			if c.err == nil {
				c.task = plans[row.PlanID].itemFor(row.ID)
			}
		}
		if c.err == nil {
			var task PlanItem
			if c.task != nil {
				task = *c.task
			}
			c.after, c.err = r.host.FallbackAfter(ctx, row.Todo, task.requestGate, task.after)
		}
		if id := parkedBlocker(row.Todo); id != "" {
			named[id] = projection.BlockerTodo{}
		}
		for _, id := range c.after {
			named[wireids.TodoID(id)] = projection.BlockerTodo{}
		}
	}
	r.ResolveBlockers(ctx, named, *req)
	for _, c := range candidates {
		row := &list[c.index]
		if c.err != nil {
			todolist.RejectInput(ctx)
			row.BlockerReadFailed = true
			row.readinessWaits = []assistantwire.TodoWait{checkingPrerequisites(req.Lang)}
			continue
		}
		row.waitFor(nil, c.after, named, false)
	}
	r.fallbackPrerequisites(ctx, list, named, req)
	return named
}

func checkingPrerequisites(lang i18n.Lang) assistantwire.TodoWait {
	return assistantwire.TodoWait{
		Kind: assistantwire.TodoWaitKindExternalEvent, WaitingOn: i18n.T(lang, "assistant-tasks.checking_prerequisites"),
	}
}

// waitFor adds the blockers active and the prerequisites after to what the row waits for. replaceAfter narrows its
// After to the prerequisites that still hold it.
func (row *listedTodo) waitFor(active []db.TodoBlockerRow, after []string, named targets, replaceAfter bool) {
	blockers, waits, left := taskview.ProjectReadiness(len(active), func(i int) (string, string, string, string, int) {
		b := active[i]
		return b.ID, b.Kind, b.TargetRef, b.State, b.Attempts
	}, after, named, true, replaceAfter, nil)
	if replaceAfter {
		row.After = left
	}
	row.ActiveBlockers = append(row.ActiveBlockers, blockers...)
	row.readinessWaits = append(row.readinessWaits, waits...)
}

func doneEdges(edges []db.TodoBlockerRow) (states map[string]map[wireids.TodoID]string, refs map[string][]string, cancelled map[string]map[wireids.TodoID]bool) {
	return taskview.CollectTodoDoneEdgeStates(len(edges), func(i int) (string, string, string, string) {
		return edges[i].TodoID, edges[i].Kind, edges[i].TargetRef, edges[i].State
	})
}

func prerequisiteIDs(list []ListedTodo, refs map[string][]string, cancelled map[string]map[wireids.TodoID]bool, resolved targets) ([][]wireids.TodoID, targets) {
	return taskview.CollectRowPrerequisiteIDs(len(list), func(i int) (string, bool, []string, []string) {
		return list[i].ID, list[i].open(), list[i].Todo.After, list[i].PrerequisiteBlockers
	}, refs, cancelled, resolved)
}

func (r *Reader) fallbackPrerequisites(ctx context.Context, list []ListedTodo, resolved targets, req *Request) {
	ids, missing := prerequisiteIDs(list, nil, nil, resolved)
	if len(ids) == 0 {
		return
	}
	r.ResolveBlockers(ctx, missing, *req)
	named := taskview.MergeBlockerTargets(resolved, missing)
	for i := range list {
		if len(ids[i]) > 0 {
			list[i].Prerequisites = r.prerequisites(ctx, list[i].Todo, ids[i], named, nil, list[i].PrerequisiteBlockers, nil, "", req)
		}
	}
}

func (r *Reader) prerequisites(ctx context.Context, todo todobook.Todo, ids []wireids.TodoID, named targets, edgeStates map[wireids.TodoID]string, blockedIDs []string, siblingTitles map[wireids.TodoID]string, requestGate string, req *Request) []assistantwire.PlanTaskPrerequisite {
	if len(ids) == 0 {
		return nil
	}
	root := requestGate
	if root == "" && todo.PartOf != "" && r.book.HasRequestGate(todo.PartOf) {
		root = todo.PartOf
	}
	return taskview.ResolvePrerequisites(ids, named, edgeStates, blockedIDs, siblingTitles, req.Extension, func(id wireids.TodoID) (bool, bool) {
		if root == "" && !todo.RequireAcceptedAfter {
			return false, false
		}
		dep, ok := r.book.Now(id.String())
		return true, ok && r.host.Accepted(ctx, dep, root)
	})
}

// PlanPrerequisites are what each task of a plan waits for, nil for a task that waits for nothing or when the stored
// edges cannot be read. todoIDs and gates are each task's own to-do and the request whose review gates it.
func (r *Reader) PlanPrerequisites(ctx context.Context, tasks []todobook.PrerequisiteTask, todoIDs, gates []string, req Request) [][]assistantwire.PlanTaskPrerequisite {
	todos, idsByTask, stored, named, siblings := r.book.PlanPrerequisites(tasks)
	if len(named) == 0 {
		return nil
	}
	var edgeStates map[string]map[wireids.TodoID]string
	var edgeRefs map[string][]string
	var cancelled map[string]map[wireids.TodoID]bool
	if r.blockers != nil && len(stored) > 0 {
		edges, err := r.blockers.ListTodoReadinessBlockers(ctx, stored)
		if err != nil {
			todolist.RejectInput(ctx)
			r.host.Logf("todo projection: read plan prerequisites: %v", err)
			return nil
		}
		edgeStates, edgeRefs, cancelled = doneEdges(edges)
		taskview.AddEdgeRefTargets(named, edgeRefs)
	}
	r.ResolveBlockers(ctx, named, req)
	out := make([][]assistantwire.PlanTaskPrerequisite, len(tasks))
	for i, ids := range idsByTask {
		if len(ids) == 0 {
			continue
		}
		id := todoIDs[i]
		ids = taskview.ReconcilePlanTaskPrerequisiteIDs(id, ids, edgeRefs[id], cancelled[id])
		out[i] = r.prerequisites(ctx, todos[i], ids, named, edgeStates[id], nil, siblings, gates[i], &req)
	}
	return out
}

func parkedBlocker(t todobook.Todo) wireids.TodoID {
	if sv := t.Supervision; sv != nil && sv.State == todobook.ReviewParked && sv.Parked != nil && sv.Parked.Handoff == nil && sv.Parked.Evidence != nil {
		return taskview.BlockerTodoID("", sv.Parked.Evidence.Target)
	}
	return ""
}

// ResolveBlockers fills in the titles and statuses of the to-dos named, including those outside the current page or
// view recheck, and returns them. An extension is not told of one it is not shown.
func (r *Reader) ResolveBlockers(ctx context.Context, named map[wireids.TodoID]projection.BlockerTodo, req Request) map[wireids.TodoID]projection.BlockerTodo {
	if len(named) == 0 {
		return named
	}
	fallback := i18n.T(req.Lang, "assistant-tasks.linked_task")
	r.book.ResolveBlockerTargets(named, fallback)
	if req.Extension {
		taskview.RedactBlockerTargets(named, fallback, func(ids []string) map[string]bool { return r.host.Shown(ctx, ids) })
	}
	return named
}
