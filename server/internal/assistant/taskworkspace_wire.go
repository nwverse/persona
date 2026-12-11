package assistant

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The Task Workspace read views' side of the root package: what a to-do's causal trace and journey read of the to-do
// book, the started plans' queues and the asks, what the merge train reads of the open to-dos with a PR and their
// repositories, and the merge train's observation times on a to-do's stage, which the PR status watch writes.

type mergeTrainTiming struct {
	QueuedAt time.Time `json:"queued_at"`
	LeftAt   time.Time `json:"left_at,omitzero"`
}

// noteMergeTrainObservation keeps first-observed and terminal times for the legacy read endpoint.
func (st *todoStage) noteMergeTrainObservation(status TodoPRStatus, previous *TodoPRStatus, now time.Time) {
	_, _, prURL, ok := mergetrain.ParsePRURL(status.URL)
	if !ok {
		return
	}
	timing := st.MergeTrain[prURL]
	switch status.State {
	case "open":
		if !timing.QueuedAt.IsZero() && timing.LeftAt.IsZero() {
			return
		}
		timing = mergeTrainTiming{QueuedAt: now}
		if previous != nil && previous.State == "open" && !previous.CheckedAt.IsZero() {
			timing.QueuedAt = previous.CheckedAt
		}
	case "merged", "closed":
		if timing.QueuedAt.IsZero() && previous != nil && previous.State == "open" {
			timing.QueuedAt = previous.CheckedAt
		}
		if timing.QueuedAt.IsZero() || !timing.LeftAt.IsZero() {
			return
		}
		timing.LeftAt = now
	default:
		return
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	if st.MergeTrain == nil {
		st.MergeTrain = make(map[string]mergeTrainTiming)
	}
	st.MergeTrain[prURL] = timing
}

func (st *todoStage) pruneMergeTrain() {
	if len(st.MergeTrain) == 0 {
		return
	}
	kept := make(map[string]bool, len(st.PRs)+1)
	for _, ref := range append([]string{st.PR}, st.PRs...) {
		if _, _, url, ok := mergetrain.ParsePRURL(ref); ok {
			kept[url] = true
		}
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	maps.DeleteFunc(st.MergeTrain, func(url string, _ mergeTrainTiming) bool { return !kept[url] })
}

// mergeTrainTodo is an open to-do with an observed PR, as the merge train reads it.
type mergeTrainTodo struct{ t Todo }

func (m mergeTrainTodo) ID() string { return m.t.ID }

func (m mergeTrainTodo) Entries(excluded map[string]bool) []mergetrain.Entry {
	return mergeTrainTaskEntries(m.t, excluded)
}

// mergeTrainTasks are the open, uncancelled to-dos with an observed PR, copied from the to-do book.
func (s *Service) mergeTrainTasks() []mergeTrainTask {
	s.todos.mu.RLock()
	var todos []mergeTrainTask
	for _, todo := range s.todos.todos {
		if todo.DoneAt == nil && !todo.Cancelled() && (todo.PRStatus != nil || len(todo.OtherPRs) > 0) {
			todos = append(todos, mergeTrainTodo{copyTodoLocked(todo)})
		}
	}
	s.todos.mu.RUnlock()
	return todos
}

// mergeTrainPRExclusions are the PR keys each of the to-dos ids links in a role other than delivery, by to-do.
func (s *Service) mergeTrainPRExclusions(ctx context.Context, ids []string) (map[string]map[string]bool, error) {
	out := make(map[string]map[string]bool)
	if len(ids) == 0 {
		return out, nil
	}
	if batch, ok := s.store().(todoRepositoryBatchStore); ok {
		bindings, err := batch.ListTodoRepositories(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, rows := range bindings {
			out[id] = nonDeliveryPRKeys(rows)
		}
		return out, nil
	}
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, id := range ids {
			rows, err := s.todoRepositoryBindings(ctx, id)
			if err != nil {
				return nil, err
			}
			out[id] = nonDeliveryPRKeys(rows)
		}
	}
	return out, nil
}

func mergeTrainTaskEntries(todo Todo, excluded map[string]bool) []mergetrain.Entry {
	var entries []mergetrain.Entry
	add := func(status TodoPRStatus) {
		if status.State != "open" || excluded[normalizePRKey(status.URL)] {
			return
		}
		repo, number, pr, ok := mergetrain.ParsePRURL(status.URL)
		if !ok {
			return
		}
		queuedAt := todo.mergeTrain[pr].QueuedAt
		if queuedAt.IsZero() {
			queuedAt = status.CheckedAt
			if queuedAt.IsZero() {
				queuedAt = todo.CreatedAt
			}
		}
		entries = append(entries, mergetrain.Entry{TodoID: todo.ID, RepoKey: repo, PRNumber: number, PRURL: pr, QueuedAt: queuedAt,
			Approved:    strings.EqualFold(status.Review, "approved") && !status.Draft,
			ChecksGreen: strings.EqualFold(status.Checks, "success") && !status.Draft && !status.Conflicts,
			Conflicts:   status.Conflicts, HeadOID: status.HeadOID, CheckedAt: status.CheckedAt})
	}
	if todo.PRStatus != nil {
		add(*todo.PRStatus)
	}
	for _, status := range todo.OtherPRs {
		add(status)
	}
	return entries
}

// journeyTodo is a to-do as a causal trace or journey reads it.
type journeyTodo struct{ t Todo }

func (j journeyTodo) ID() string    { return j.t.ID }
func (j journeyTodo) Title() string { return j.t.Title }
func (j journeyTodo) DTO() any      { return j.t }

// todoJourneyInput is to-do todo's journey input, its lifecycle and graph included when lifecycleAndGraph, and an
// extension's view of its neighbors when extension.
func (s *Service) todoJourneyInput(ctx context.Context, todo Todo, lifecycleAndGraph, extension bool) (journey.Input, error) {
	return s.traceJourneyInput(ctx, journeyTodo{todo}, lifecycleAndGraph, extension)
}

// traceTaskNow is to-do id as the to-do book has it now; false when the book has none.
func (s *Service) traceTaskNow(id string) (traceTask, bool) {
	todo, ok := s.todoNow(id)
	if !ok {
		return nil, false
	}
	return journeyTodo{todo}, true
}

// traceQueue is where to-do id waits in the started plans' admission queues.
func (s *Service) traceQueue(ctx context.Context, id string) []journey.QueueItem {
	var out []journey.QueueItem
	for _, plan := range s.queueCandidatePlans(ctx) {
		if plan == nil {
			continue
		}
		for i, task := range plan.Tasks {
			if task.TodoID != id || task.Queue == nil {
				continue
			}
			out = append(out, journey.QueueItem{PlanID: assistantwire.TodoJourneyID(plan.ID), PlanUpdatedAt: plan.UpdatedAt, TaskIndex: i, TodoID: assistantwire.TodoJourneyID(task.TodoID),
				Queue: &journey.Queue{Key: task.Queue.Key, Reason: task.Queue.Reason, QueuedAt: task.Queue.QueuedAt, Blockers: slices.Clone(task.Queue.Blockers)}})
		}
	}
	return out
}

// traceAskWaiting says whether the to-do task waits on the owner's answer, and since when: an open decision or a
// pending outside backing on it, else an open ask of the owner it holds. task is one traceTaskNow, traceNeighbors or
// todoJourneyInput made.
func (s *Service) traceAskWaiting(ctx context.Context, task traceTask) (bool, time.Time) {
	todo := task.(journeyTodo).t
	if ask, ok := s.askCopy(todo.ID); ok && (decisionOpen(&ask, todo) || s.outsideBackingPending(todo.ID)) {
		return true, ask.AskedAt
	}
	if a, ok := s.askTodoOf(ctx, todo.ID); ok && todo.DoneAt == nil && !a.ByDefault && a.AnsweredAt.IsZero() && a.DroppedAt.IsZero() && !a.held(time.Now()) {
		return true, a.AskedAt
	}
	return false, time.Time{}
}

// traceNeighbors are the to-do task's current one-hop relations (todoJourneyNeighbors). task is one traceTaskNow,
// traceNeighbors or todoJourneyInput made.
func (s *Service) traceNeighbors(task traceTask) []traceTask {
	neighbors := s.todoJourneyNeighbors(task.(journeyTodo).t)
	out := make([]traceTask, len(neighbors))
	for i, neighbor := range neighbors {
		out[i] = journeyTodo{neighbor}
	}
	return out
}

// todoJourneyNeighbors returns only current one-hop relations; invisible extension neighbors are removed by the caller.
func (s *Service) todoJourneyNeighbors(todo Todo) []Todo {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	ids := map[string]bool{}
	for _, id := range append(slices.Clone(todo.After), todo.PartOf, todo.SplitFrom, todo.MergedInto) {
		if id != "" {
			ids[id] = true
		}
	}
	for id, other := range s.todos.todos {
		if id == todo.ID {
			continue
		}
		if other.PartOf == todo.ID || other.SplitFrom == todo.ID || other.MergedInto == todo.ID || slices.Contains(other.After, todo.ID) {
			ids[id] = true
		}
	}
	out := make([]Todo, 0, len(ids))
	for id := range ids {
		if neighbor := s.todos.todos[id]; neighbor != nil {
			out = append(out, copyTodoLocked(neighbor))
		}
	}
	slices.SortFunc(out, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	return out
}
