package readmodel

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Collect lists the to-dos ids (nil: all) as GET /api/v1/todos does, newest created first: each formatted, with its
// decision review, its ask while one waits and, while open and nobody works on it, why; with withBriefs also what was
// asked and who carried it, and with reports the report a finished turn waits to hand over, neither of which the view
// reads. The rows have no view yet: Project works it out. An error when the to-dos or their decision reviews cannot
// be read.
func (r *Reader) Collect(ctx context.Context, withBriefs, reports bool, ids map[string]bool, zone *time.Location) ([]ListedTodo, error) {
	if err := r.host.EnsureLoaded(ctx); err != nil {
		return nil, err
	}
	rows, err := r.book.ListedRows(ctx, ids, nil)
	if err != nil {
		return nil, err
	}
	list := r.listed(rows)
	records.ExtraSteps(list, func(t ListedTodo) string { return t.PartOf }, func(t ListedTodo) string { return t.ID }, func(t *ListedTodo) { t.HasChildren = true })
	return r.hydrate(ctx, list, withBriefs, reports, ids, zone)
}

// CollectRead is Collect of rows the caller already read from the book, without briefs.
func (r *Reader) CollectRead(ctx context.Context, rows []todobook.ListedTodo, ids map[string]bool, zone *time.Location) ([]ListedTodo, error) {
	return r.hydrate(ctx, r.listed(rows), false, true, ids, zone)
}

func (r *Reader) listed(rows []todobook.ListedTodo) []ListedTodo {
	list := make([]ListedTodo, 0, len(rows))
	for _, row := range rows {
		list = append(list, ListedTodo{Todo: r.host.FormatOwned(row.Todo()), HasChildren: row.HasChildren()})
	}
	return list
}

func (r *Reader) hydrate(ctx context.Context, list []ListedTodo, withBriefs, reports bool, ids map[string]bool, zone *time.Location) ([]ListedTodo, error) {
	asks := r.host.Asks(ctx, zone, ids) // once the todos are let go: it reads them itself
	todolist.ObserveInput(ctx, asks, func(ctx context.Context) map[string]TodoAsk { return r.host.Asks(ctx, zone, ids) })
	for i := range list {
		if a, ok := asks[list[i].ID]; ok {
			list[i].Ask = &a
		}
	}
	if err := r.host.DecisionReviews(ctx, list); err != nil {
		return nil, err
	}
	r.Freshness(ctx, list, ids, r.views.Now())
	if reports {
		r.resultReports(ctx, list) // before the briefs, which leave checks that only echo the request out of a row
	}
	var history map[string]todobook.Todo
	if withBriefs {
		history = HistoricalRows(list)
		if err := r.host.Briefs(ctx, list, history, ids); err != nil {
			return nil, err
		}
	}
	saved, err := r.gatedPieces(ctx, list, history)
	if err != nil {
		return nil, err
	}
	for i := range list {
		row := &list[i]
		if root, ok := saved.rootOf(row); ok {
			// An empty array tells clients this piece passed the manager's gate.
			row.PrerequisiteBlockers = append([]string{}, r.host.RequestBlockers(ctx, row.ID, root, row.cachedPlan.ownerAfter(row.ID, root), saved.edges)...)
		}
		if a := row.Ask; a != nil {
			a.Card = projection.DecisionCardWithDirection(Facts(*row, nil, zone), len(a.Questions) > 0, func(id string) bool { return r.host.IsLeader(ctx, id) })
		}
		if o, ok := r.orphans.Snapshot(row.ID); ok && row.DoneAt == nil {
			row.Orphaned = &o
		}
	}
	// Newest first; equal times by id, so unchanged state is the same bytes whatever order the map gave (the ETag).
	todolist.SortByCreatedDesc(list, func(t *ListedTodo) (time.Time, string) { return t.CreatedAt, t.ID })
	return list, nil
}

// resultReports gives each row the report a finished turn of it waits to hand over. A kept list is read again when one of
// them changes.
func (r *Reader) resultReports(ctx context.Context, list []ListedTodo) {
	_, kept := todolist.InputsFromContext(ctx)
	var ids []string
	var told []*assistantwire.TaskResultReport
	for i := range list {
		row := &list[i]
		row.ResultReport = r.host.ResultReport(ctx, row.Todo)
		if kept && row.DoneAt == nil && row.Supervision != nil && row.Origin != "" {
			ids, told = append(ids, row.ID), append(told, row.ResultReport)
		}
	}
	if len(ids) == 0 {
		return
	}
	todolist.ObserveInput(ctx, told, func(ctx context.Context) []*assistantwire.TaskResultReport {
		current := make([]*assistantwire.TaskResultReport, 0, len(ids))
		for _, id := range ids {
			row, _ := r.book.Now(id)
			current = append(current, r.host.ResultReport(ctx, row))
		}
		return current
	})
}

// gatedPieces are the pieces of a list whose request reviews what they wait for, read for all of them at once.
type gatedPieces struct {
	parents map[string]todobook.Todo // by id, of the pieces' requests that gate them
	edges   taskapp.SavedPrerequisites
}

// rootOf is the request that gates row, when one does.
func (g gatedPieces) rootOf(row *listedTodo) (string, bool) {
	if !row.needsPiecePrerequisites() {
		return "", false
	}
	root, ok := g.parents[row.PartOf]
	return root.ID, ok
}

// gatedPieces reads the request-gated pieces' plans in one batch before the row pass, so a list never makes one plan
// query per piece, and keeps each on its row. Storeless, each id still reads the in-memory plan; a missing plan is
// nil, and another read error fails the whole list.
func (r *Reader) gatedPieces(ctx context.Context, list []ListedTodo, history map[string]todobook.Todo) (gatedPieces, error) {
	if !slices.ContainsFunc(list, func(t ListedTodo) bool { return t.needsPiecePrerequisites() }) {
		return gatedPieces{}, nil
	}
	if history == nil {
		history = HistoricalRows(list)
	}
	out := gatedPieces{parents: map[string]todobook.Todo{}}
	var ids []string
	known := map[string]bool{}
	for i := range list {
		row := &list[i]
		if !row.needsPiecePrerequisites() {
			continue
		}
		if _, read := out.parents[row.PartOf]; !read {
			root, ok := history[row.PartOf]
			if !ok {
				root, ok = r.book.Now(row.PartOf)
			}
			if !ok || !root.RequireAcceptedAfter {
				continue
			}
			out.parents[row.PartOf] = root
		}
		if row.PlanID != "" && !known[row.PlanID] {
			known[row.PlanID] = true
			ids = append(ids, row.PlanID)
		}
	}
	plans, err := r.host.Plans(ctx, ids)
	if err != nil {
		return gatedPieces{}, err
	}
	for i := range list {
		if row := &list[i]; row.PlanID != "" {
			if _, gated := out.rootOf(row); gated {
				// Every plan id was read in the batch; no entry is a plan that does not exist.
				row.cachedPlan, row.cachedPlanKnown = plans[row.PlanID], true
			}
		}
	}
	out.edges = taskapp.ReadPrerequisites(ctx, r.blockers, len(list), func(i int) (string, bool) {
		row := &list[i]
		return row.ID, row.needsPiecePrerequisites() && (history[row.PartOf].RequireAcceptedAfter || r.book.HasRequestGate(row.PartOf))
	})
	return out, nil
}

// FillHistorical fills a cold row from its full record t, which a header-only read left out; false when the record is
// not the one the row was listed from.
func (r *Reader) FillHistorical(row *ListedTodo, t *todobook.Todo) bool {
	if t.StateRevision != row.StateRevision || !records.SameStoredTime(t.UpdatedAt, row.UpdatedAt) || row.Historical != nil && t.Historical.Link.BriefID != row.Historical.Link.BriefID {
		return false
	}
	full := r.host.FormatOwned(todobook.CopyTodo(t))
	row.Notes, row.Supervision, row.CancelledReason = full.Notes, full.Supervision, full.CancelledReason
	if b := t.Historical.Brief; b != nil {
		v := b.View()
		row.Brief = &v
		row.Todo = WithoutRequestEcho(row.Todo, v)
	}
	return true
}

// Neighborhood looks up to-do id's subtree and parent: the ids to read it with, and the rows its direction and parent
// titles come from. Sibling metadata participates only in legacy umbrella direction inheritance; the siblings'
// execution facts and sessions are never projected. Nil when there is no such to-do.
func (r *Reader) Neighborhood(id string, directions bool) (map[string]bool, []ListedTodo) {
	ids, rows := r.book.DetailNeighborhood(id, directions)
	if ids == nil {
		return nil, nil
	}
	hierarchy := make([]ListedTodo, 0, len(rows))
	for _, row := range rows {
		hierarchy = append(hierarchy, ListedTodo{Todo: row})
	}
	return ids, hierarchy
}

// Freshness fills in how fresh each open row's owner decision is, of the rows selected (nil: all).
func (r *Reader) Freshness(ctx context.Context, list []ListedTodo, selected map[string]bool, now time.Time) {
	overviewdigest.HydrateDecisionFreshness(ctx, r.lifecycle, selected, now, len(list), func(i int) (string, bool, *assistantwire.TodoLifecycle, assistantwire.DecisionCheck, time.Time, bool) {
		row := &list[i]
		var check assistantwire.DecisionCheck
		if row.Ask != nil {
			check = row.Ask.SourceCheck
		}
		since, waiting := decisionWaitingSince(row)
		return row.ID, row.DoneAt == nil, &row.TodoLifecycle, check, since, waiting
	})
}

// decisionWaitingSince is when a row's current owner wait began, mirroring the web Overview's decisionSinceAt: the
// ask's asked_at, the latest supervision review, else creation for an ask to-do. false means the row is not an owner
// decision/verification row.
func decisionWaitingSince(t *listedTodo) (time.Time, bool) {
	if a := t.Ask; a != nil && !a.AskedAt.IsZero() {
		return a.AskedAt, true
	}
	if t.Supervision != nil {
		for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
			if at := t.Supervision.Reviews[i].At; !at.IsZero() {
				return at, true
			}
		}
	}
	if askround.IsAskTodo(t.ID) {
		return t.CreatedAt, true
	}
	return time.Time{}, false
}
