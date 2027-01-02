package readmodel

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/boardview"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskReadProjection is one to-do as the Core task list reads it.
type TaskReadProjection = taskReadProjection

type taskReadProjection struct {
	Historical   bool
	Summary      assistantwire.TaskSummary
	View         assistantwire.TodoSummary
	Wait         *assistantwire.TodoWait
	NextChangeAt time.Time
	Fingerprint  [32]byte
	Listed, Own  bool // in this list; a concern or a question of the owner's, which a list without owner rows may leave out
}

// TodoProjection is a list's facts and their views, each ranked within its section; Facts[i] and Views[i] are the
// list's i-th row.
type TodoProjection = todoProjection

type todoProjection struct {
	HistoricalEvidence map[string]todobook.Todo
	Facts              []projection.Facts
	Views              []assistantwire.TodoSummary
	Waits              []*assistantwire.TodoWait
	Sections           []string
	PrimaryWaits       []*assistantwire.TodoPrimaryWait
	Tasks              []TaskReadProjection
	Repos              map[string][]repository.TaskRepository
	Err                error
	TaskListErr        error // degraded rows can be displayed but cannot replace a complete snapshot
}

// Historical says whether row i is settled history: nothing but a write changes how it reads.
func (p todoProjection) Historical(i int) bool {
	return i < len(p.Tasks) && p.Tasks[i].Historical && p.Tasks[i].NextChangeAt.IsZero() && p.Views[i].NextChangeAt.IsZero()
}

// ByID is the view of each to-do, by id.
func (p todoProjection) ByID() map[string]assistantwire.TodoSummary {
	out := make(map[string]assistantwire.TodoSummary, len(p.Views))
	for i, f := range p.Facts {
		out[f.ID] = p.Views[i]
	}
	return out
}

// Counts are the list's numbers.
func (p todoProjection) Counts() assistantwire.TodoCounts {
	return projection.Counts(p.Facts, p.Views)
}

// SharedBlockers are prerequisites or external blockers shared by open to-dos.
func (p todoProjection) SharedBlockers() []assistantwire.TodoSharedBlocker {
	return projection.SharedBlockers(p.Facts, p.Views)
}

// Apply gives every row of list, which p projects, its view.
func (p todoProjection) Apply(list []ListedTodo) {
	if p.Err != nil {
		return
	}
	for i := range list {
		list[i].View = &p.Views[i]
		list[i].StateRevision = max(list[i].StateRevision, p.Facts[i].StateRevision)
		list[i].Wait = p.Waits[i]
		list[i].StateSection = p.Sections[i]
		list[i].PrimaryWait = p.PrimaryWaits[i]
		if p.Tasks != nil {
			list[i].TaskSummary = &p.Tasks[i].Summary
		}
	}
}

// Detail is to-do id of list as one item answers it, with the sessions its view read; false when list has no such row.
func (p todoProjection) Detail(list []ListedTodo, id string) (ListedTodo, []proto.Session, bool) {
	i := slices.IndexFunc(list, func(t ListedTodo) bool { return t.ID == id })
	if i == -1 {
		return ListedTodo{}, nil, false
	}
	t := list[i]
	t.View.Rank = 0 // A detail response is a one-item list for ordering purposes.
	return t, p.Facts[i].Sessions, true
}

// Project works out the view of every to-do of list at now. list holds the rows as Collect lists them. The sessions
// read are those of the active runs of the to-dos the projection reads as open (a failed start included, whose runs
// still date its last activity), each computer asked once, and with them the pending cards of those runs.
//
// For a subset, superseded supplies failed-start relationships from the whole list that the subset might not contain,
// and bounded keeps the plan reads to it. legacy uses the legacy placements for shared view tracking; without it the
// summaries are flat, as Core reads and their revision take them.
func (r *Reader) Project(ctx context.Context, list []ListedTodo, now time.Time, req Request, superseded map[string][2]string, bounded, legacy bool) TodoProjection {
	ctx = roundread.With(ctx)
	inputs, _ := todolist.InputsFromContext(ctx)
	if inputs != nil {
		inputs.MarkRead(now)
	}
	states, err := r.displays(ctx, list, now)
	if err != nil {
		todolist.RejectInput(ctx)
		return TodoProjection{Err: err}
	}
	ids := rowIDs(list)
	repos, err := r.host.Repositories(ctx, ids)
	if err != nil {
		return TodoProjection{Err: err}
	}
	gateRows(list, repos)
	named := r.readiness(ctx, list, states, &req, bounded, ids)
	if err := r.startWaits(ctx, list, states, now, bounded, ids); err != nil {
		return TodoProjection{Err: err}
	}
	facts, err := r.factsOf(ctx, list, &req, now, superseded)
	if err != nil {
		return TodoProjection{Err: err}
	}
	p := TodoProjection{Facts: facts, Repos: repos,
		Views: make([]assistantwire.TodoSummary, len(list)), Waits: make([]*assistantwire.TodoWait, len(list)),
		Sections: make([]string, len(list)), PrimaryWaits: make([]*assistantwire.TodoPrimaryWait, len(list)),
		Tasks: make([]TaskReadProjection, len(list))}
	links := r.briefFacts(list)
	for i := range facts {
		f := &facts[i]
		if p.TaskListErr == nil && f.BlockerReadFailed {
			p.TaskListErr = fmt.Errorf("incomplete projection for todo %s", f.ID)
		}
		req.Prefs.Apply(f)
		if canonical, ok := states[f.ID]; ok {
			f.Canonical = &canonical
			f.StateRevision = max(f.StateRevision, canonical.StateRevision)
			if target, ok := named[projection.WaitTodoTarget(canonical)]; ok {
				f.CanonicalWaitTodo = &target
			}
		}
		if len(named) > 0 {
			if target, ok := named[parkedBlocker(list[i].Todo)]; ok {
				f.Supervision.Parked.TargetTodo = &target
			}
		}
		if target, ok := superseded[f.ID]; ok && !f.HasPriorAgentRound() {
			f.Superseded = true
			f.SupersededBy, f.SupersededByTitle = target[0], target[1]
		}
		row, task, bf := &list[i], &p.Tasks[i], links[f.ID]
		task.Summary.RolePipeline = row.RolePipeline
		task.Historical = bf.Historical()
		var mode assistantwire.CompletionMode
		if bf.HasEntry() || bf.Known() {
			f.WorkModeNow, mode = bf.WorkMode(), bf.CompletionMode()
		}
		work := row.classifyTask(bf.HasCriteria() || len(repos[row.ID]) > 0)
		task.Own = row.IsConcern() || askround.IsAskTodo(row.ID)
		task.Listed = assistantwire.ListedTaskRow(row.HasChildren, work, req.Checklist, row.IsConcern(), askround.IsAskTodo(row.ID), assistantwire.OwnerRowsEnabled(ctx))
		f.RequiresDeployment = taskapp.EffectiveDeliveryGate(req.DeliveryGate, mode) == taskapp.DeliveryGateLive
	}
	lang := string(i18n.From(ctx).Or(req.Lang))
	visitTask := func(i int, view assistantwire.TodoSummary, wait *assistantwire.TodoWait, _ string, blocker assistantwire.TodoBlockerID) {
		row, read := &list[i], &p.Tasks[i]
		task := taskview.SummaryAt(req.Manager, &facts[i], view, wait, blocker != "", now)
		task.DoneReason = row.DoneReason
		if row.Supervision != nil && !assistantwire.TaskListFilterClosed.Matches(task.Phase) {
			scope := row.Supervision.DoneWhen
			if row.Brief != nil && row.Brief.Criteria != nil {
				scope = row.Brief.Criteria
			}
			progress := records.StoryProgress(row.Supervision.Criteria, scope, row.ReopenedAt)
			task.StoryProgress, row.StoryProgress = progress, progress
		}
		task.RolePipeline = rolepipeline.ReconciledSummaryIn(read.Summary.RolePipeline, view, wait, lang)
		taskview.ApplyPipelineAttention(&task, task.RolePipeline)
		task.Wait = taskview.NameBlockedBy(task.Wait, row.ActiveBlockers, nil)
		read.Summary, read.View, read.Wait, read.NextChangeAt = task, view, wait, projection.NextChangeBoundary(view.NextChangeAt, &facts[i], now)
	}
	projection.VisitReadRows(facts, now, legacy, func(i int, view assistantwire.TodoSummary, wait *assistantwire.TodoWait, section string, blocker assistantwire.TodoBlockerID) {
		list[i].RolePipeline = rolepipeline.ReconciledSummaryIn(list[i].RolePipeline, view, wait, lang)
		p.Views[i], p.Waits[i], p.Sections[i] = view, wait, section
		if inputs != nil {
			inputs.Deadline(view.NextChangeAt)
			inputs.Deadline(projection.NextReadBoundary(&facts[i], now))
		}
		p.PrimaryWaits[i] = boardview.PrimaryWait(wait, blocker, repos[list[i].ID])
	}, visitTask)
	if legacy {
		for i := range p.Views {
			if p.Views[i].Phase == assistantwire.TodoPhaseDone {
				list[i].ActiveBlockers, list[i].Prerequisites = nil, nil
			}
		}
		sumChildren(list, p.Views)
	}
	return p
}

func (r *Reader) briefFacts(list []ListedTodo) map[string]briefs.ProjectionFact {
	ids := make([]string, len(list))
	cold := map[string]briefs.ColdLink{}
	for i := range list {
		ids[i] = list[i].ID
		if h := list[i].Historical; h != nil {
			cold[ids[i]] = briefs.NewColdLink(ids[i], h.Brief, briefs.LinkFromRow(h.Link), h.Head)
		}
	}
	return r.briefs.ProjectionFacts(ids, cold)
}
