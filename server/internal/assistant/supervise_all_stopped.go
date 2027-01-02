package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Independent of the task's estimate: no observed activity or scheduled resumption.
const superviseAllStoppedAfter = 30 * time.Minute

type superviseGroup struct {
	tasks    []todobook.Todo
	sessions []proto.Session
	proven   map[[2]string]bool
	unknown  bool // a failed read, not evidence that the signal no longer holds
}

// allStoppedTasks follows persisted worker links in both directions, including
// siblings. A supervisor reference also covers assistant conversations linked to
// a task. Plans only supply source/via when linking; no plan-history read is needed.
func allStoppedTasks(t todobook.Todo, tasks []todobook.Todo) []todobook.Todo {
	if !slices.ContainsFunc(tasks, func(task todobook.Todo) bool { return task.ID == t.ID }) {
		tasks = append(slices.Clone(tasks), t)
	}
	return allStoppedTaskGroups(tasks)[t.ID]
}

// Build the topology once per watch, not once per To-do. No machine calls here.
func allStoppedTaskGroups(tasks []todobook.Todo) map[string][]todobook.Todo {
	byID := make(map[string]todobook.Todo, len(tasks))
	for _, task := range tasks {
		if task.DoneAt == nil {
			byID[task.ID] = task
		}
	}
	comps := taskapp.ConnectedTaskComponents(len(tasks), func(i int) (string, bool, string, int, func(int) (string, string, string, string, bool)) {
		task, sup := tasks[i], ""
		if task.Supervision != nil {
			sup = task.Supervision.Supervisor
		}
		return task.ID, task.DoneAt == nil, sup, len(task.Agents), func(j int) (string, string, string, string, bool) {
			a := task.Agents[j]
			return a.MachineID, a.SessionID, a.Source, a.Via, a.Active()
		}
	})
	return taskapp.GroupValuesByComponents(comps, byID)
}

// allStoppedSignal is pure so historical snapshots exercise the production rule.
// Missing/offline current members are not evidence of a stop (orphanSignal owns
// those). A completed or intentionally parked task never raises this signal.
func allStoppedSignal(t todobook.Todo, tasks []todobook.Todo, sessions []proto.Session, now time.Time, proven ...map[[2]string]bool) (supervisequeue.Signal, bool) {
	if t.Supervision == nil || t.DoneAt != nil {
		return supervisequeue.Signal{}, false
	}
	group := allStoppedTasks(t, tasks)
	members, ok := taskapp.CollectAllStoppedMembers(sessions, len(group), func(i int) (bool, string, map[[2]string]bool, int, func(int) (string, string, bool)) {
		task := group[i]
		return task.DoneAt != nil || task.Cancelled(), task.Supervision.StateOf(task), todobook.SupersededAgents(task, sessions), len(task.Agents), func(j int) (string, string, bool) {
			a := task.Agents[j]
			return a.MachineID, a.SessionID, a.Active()
		}
	})
	if !ok {
		return supervisequeue.Signal{}, false
	}
	var closedProven map[[2]string]bool
	if len(proven) > 0 {
		closedProven = proven[0]
	}
	extra := ""
	if holders := taskSettleHolders(t, sessions, closedProven, nil); holders != "" {
		extra = "settle held by: " + holders
	} else if t.Supervision != nil && t.Supervision.ResumedAt != nil {
		extra = "awaiting completion judgment for latest round"
	}
	key, detail, minutes, ok := taskapp.AllStoppedSummary(members, sessions, now, superviseAllStoppedAfter, extra, closedProven)
	if !ok {
		return supervisequeue.Signal{}, false
	}
	return supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigAllStopped, Key: key, Detail: detail, Minutes: minutes}, true
}

type allStoppedBatchKey struct{}
type allStoppedChecks map[string]supervisequeue.Signal

// Validate a digest batch before its first delivery. Waking the leader with one
// copy must not invalidate the copy its own supervisor is about to receive.
// The context lasts only for this dispatch; retries and queue drains check again.
func (s *Service) allStoppedBatch(ctx context.Context, signals []supervisequeue.Signal) (context.Context, []supervisequeue.Signal, []supervisequeue.Signal) {
	checks := allStoppedChecks{}
	if !slices.ContainsFunc(signals, func(g supervisequeue.Signal) bool { return g.Kind == supervisequeue.SigAllStopped }) {
		return ctx, signals, nil
	}
	known := s.ensureTodosLoaded(ctx) == nil
	var ready, retry []supervisequeue.Signal
	var tasks []todobook.Todo
	if known {
		tasks = s.book().OpenTracked(ctx)
	}
	groups := allStoppedTaskGroups(tasks)
	lists := machineSessions{}
	now := time.Now()
	for _, g := range signals {
		if g.Kind != supervisequeue.SigAllStopped {
			ready = append(ready, g)
			continue
		}
		if !known {
			retry = append(retry, g)
			continue
		}
		checks[g.ID()] = supervisequeue.Signal{}
		if t, ok := s.book().Now(g.Todo); ok {
			group := s.allStoppedGroup(ctx, t, groups[t.ID], lists)
			if group.unknown {
				retry = append(retry, g)
				continue
			}
			if fresh, holds := allStoppedSignal(t, group.tasks, group.sessions, now, group.proven); holds && fresh.Key == g.Key {
				checks[g.ID()] = fresh
			}
		}
		ready = append(ready, g)
	}
	return context.WithValue(ctx, allStoppedBatchKey{}, checks), ready, retry
}

func (s *Service) checkedAllStopped(ctx context.Context, t todobook.Todo, g supervisequeue.Signal) (supervisequeue.Signal, bool) {
	if checks, ok := ctx.Value(allStoppedBatchKey{}).(allStoppedChecks); ok {
		if fresh, found := checks[g.ID()]; found {
			return fresh, fresh.Kind == supervisequeue.SigAllStopped && fresh.Key == g.Key
		}
	}
	var tasks []todobook.Todo
	if s.ensureTodosLoaded(ctx) == nil {
		tasks = s.book().OpenTracked(ctx)
	}
	group := s.allStoppedGroup(ctx, t, tasks, machineSessions{})
	fresh, holds := allStoppedSignal(t, group.tasks, group.sessions, time.Now(), group.proven)
	return fresh, !group.unknown && holds && fresh.Key == g.Key
}

// allStoppedGroup shares the watch's machine-list cache. Overlay the manager's
// ledger: a node list can predate a newly scheduled wake or a decision card.
func (s *Service) allStoppedGroup(ctx context.Context, t todobook.Todo, tasks []todobook.Todo, lists machineSessions) superviseGroup {
	group := superviseGroup{tasks: allStoppedTasks(t, tasks)}
	for _, task := range group.tasks {
		if task.Supervision != nil && (task.Supervision.StateOf(task) == todobook.ReviewParked || task.Supervision.StateOf(task) == todobook.ReviewPending) {
			return group // already known to be ineligible; no read is needed
		}
	}
	if !s.loadWork(ctx) {
		group.unknown = true
		return group // no evidence, not "no wakes"
	}
	if !s.accept.Ready(ctx) {
		group.unknown = true
		return group // a failed card-ledger read is not "no pending answers"
	}
	machines, links := map[string]bool{}, make([]map[[2]string]bool, len(group.tasks)) // each task's linked sessions
	for i, task := range group.tasks {
		links[i] = map[[2]string]bool{}
		if a, ok := s.accept.Ask(task.ID); ok && a.IsDecision() && !a.Stale(taskFacts(task)) &&
			a.AcceptedAt.IsZero() && a.Recommend != "" {
			return group // a current, answerable task-decision card still waits for the owner
		}
		for _, a := range task.Agents {
			if a.Active() {
				machines[a.MachineID] = true
				links[i][[2]string{a.MachineID, a.SessionID}] = true
				if _, seen := lists[a.MachineID]; !seen {
					list, err := s.sessions(ctx, a.MachineID)
					lists[a.MachineID] = machineList{list: list, err: err}
				}
			}
		}
	}
	for machine := range machines {
		if !s.machineFresh(machine) {
			group.unknown = true
			continue
		}
		list := lists[machine]
		if list.err != nil {
			group.unknown = true
			continue
		}
		for i := range list.list {
			row := &list.list[i]
			if len(roundbind.Owners(*row, list.list, links)) == 0 {
				continue // no full-machine row copies for every supervised task
			}
			c := *row
			if c.BackgroundWorking || todoruntime.BackgroundRunning(c) {
				if at := s.lastProgressAt(c.MachineID, c.SessionID); at.After(c.UpdatedAt) {
					c.UpdatedAt = at
				}
			}
			if e, ok := s.workEntry([2]string{c.MachineID, c.SessionID}); ok {
				w := e.Work
				wake := time.Time{}
				if e.WakeAt != nil {
					wake = *e.WakeAt
				}
				w.WakeAt, w.InteractionID, w.TurnAt = wake, wireids.InteractionID(e.InteractionID), e.TurnAt
				c.Work = &w
			}
			group.sessions = append(group.sessions, c)
		}
	}
	group.proven = roundbind.ProvenByTask(group.sessions, links, func(i int, own []proto.Session) roundbind.RoundProofs {
		return s.tasks.turns.RoundProofs(group.tasks[i].ID, own, s.roundLink(ctx, group.tasks[i]), s.machineFresh)
	})
	return group
}
