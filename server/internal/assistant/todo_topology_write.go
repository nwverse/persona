package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
)

type todoTopologyWrite struct {
	s       *Service
	pg      *topology.Write
	at      time.Time
	created []db.TodoRow
	edited  []db.TodoRow
	ledgers map[string]*todobook.Supervision
	write   func(*todoTopologyWrite) error
}

func (w *todoTopologyWrite) ApplyTopology(_ context.Context, at time.Time, tx *topology.Write) error {
	w.at, w.pg = at, tx
	return w.write(w)
}

func (w *todoTopologyWrite) CreatedRows() []db.TodoRow { return w.created }

func (w *todoTopologyWrite) EditedRows() []todobook.TopologyEditedRow {
	rows := make([]todobook.TopologyEditedRow, 0, len(w.edited))
	for _, row := range w.edited {
		rows = append(rows, todobook.NewTopologyEditedRow(todobook.WithTopologyEditedRowRow(row), todobook.WithTopologyEditedRowLedger(w.ledgers[row.ID])))
	}
	return rows
}

// writeTodoTopology keeps the graph still from validation through commit and cache publication. It gives
// readers the whole batch under the book's lock and releases the writers before running any notification effects.
// It reads the to-dos in ids into memory before the transaction, which must not borrow a second connection. The
// history sweep and a delete both need the book's writer, so those rows stay until it is released.
func (s *Service) writeTodoTopology(ctx context.Context, ids []string, prepare func() error, write func(*todoTopologyWrite) error) ([]todobook.Todo, error) {
	w := &todoTopologyWrite{s: s, write: write}
	result, err := s.book().Reorganize(ctx, ids, prepare, w, s.todoDB() != nil)
	if err != nil {
		return nil, err
	}
	updated := make([]todobook.Todo, 0, len(result.Updated))
	for _, row := range result.Updated {
		updated = append(updated, formatOwnedTodo(row))
	}
	for i := range result.Effects {
		out := formatOwnedTodo(result.Effects[i].Out())
		result.Effects[i].SetOut(out)
		s.runTodoRowEffects(result.Effects[i])
	}
	for _, id := range result.CategoryIDs {
		s.categoryAfterTodoWrite(ctx, id)
	}
	if len(result.Effects) > 0 || len(result.RetiredKeys) > 0 {
		s.todoRowSet(ctx, result.RetiredKeys)
	} else if len(updated) > 0 {
		s.todosChanged(ctx)
	}
	return updated, nil
}

func (w *todoTopologyWrite) lockTodos(ctx context.Context, ids []string) error {
	if w.pg == nil {
		return nil
	}
	selected := make(map[string]bool, len(ids))
	for _, id := range cleanIDs(ids) {
		selected[id] = true
	}
	todos, err := w.s.book().LockTopologyTodos(ctx, cleanIDs(ids), w.pg)
	if err != nil {
		return err
	}
	if len(todos) != len(selected) {
		return db.ErrTodoNotFound
	}
	rows := make([]db.TodoRow, len(todos))
	for i, t := range todos {
		rows[i] = todobook.RowFromTodo(t)
	}
	return w.pg.LockExpected(ctx, rows)
}

func (w *todoTopologyWrite) create(ctx context.Context, row db.TodoRow, bindings *repository.CreateBindings) error {
	if w.pg != nil {
		if err := w.pg.Create(ctx, row, bindings); err != nil {
			return err
		}
	} else if bindings != nil {
		st, ok := w.s.store().(todoRepositoryStore)
		if !ok {
			return repository.Problem("store_unavailable")
		}
		if err := st.CreateTodoWithRepositories(ctx, row, *bindings); err != nil {
			return err
		}
	}
	w.created = append(w.created, row)
	return nil
}

func (w *todoTopologyWrite) blockers() topology.Edges {
	if w.pg != nil {
		return *w.pg
	}
	edges, _ := w.s.store().(topology.Edges)
	return edges
}

func (w *todoTopologyWrite) listBlockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	if edges := w.blockers(); edges != nil {
		return edges.Blockers(ctx, id)
	}
	return nil, nil
}

func (s *Service) listTodoBlockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	if st := s.todoBlockerDB(); st != nil {
		return st.ListTodoBlockersByTodo(ctx, id)
	}
	return nil, nil
}

func (w *todoTopologyWrite) RelationBlockers() topology.Edges { return w.blockers() }

func (w *todoTopologyWrite) CreateRelationTodo(ctx context.Context, row db.TodoRow, links []repository.LinkInput) error {
	if err := w.create(ctx, row, nil); err != nil {
		return err
	}
	_, err := w.applyRepoLinks(ctx, row.ID, links)
	return err
}

func (w *todoTopologyWrite) EditRelationTodo(ctx context.Context, row db.TodoRow, edit db.TodoEdit) error {
	if w.pg != nil {
		saved, err := w.pg.Edit(ctx, row.ID, edit)
		if err != nil {
			return err
		}
		row = *saved
	} else {
		edit.Apply(&row, w.at)
	}
	w.edited = append(w.edited, row)
	return nil
}

func (w *todoTopologyWrite) CloseRelationSource(ctx context.Context, source, target string) error {
	row, err := w.s.book().CloseRelationSource(ctx, source, target, w.pg)
	if err != nil {
		return err
	}
	w.edited = append(w.edited, row)
	return nil
}

func (w *todoTopologyWrite) ProjectRelationAfter(ctx context.Context, id string) error {
	return w.projectAfter(ctx, id)
}

func (w *todoTopologyWrite) projectAfter(ctx context.Context, id string) error {
	row, err := w.s.book().ProjectRelationAfter(ctx, id, w.pg, w.created)
	if err != nil {
		return err
	}
	for i := range w.created {
		if w.created[i].ID == id {
			w.created[i] = row
			return nil
		}
	}
	for i := range w.edited {
		if w.edited[i].ID == id {
			w.edited[i] = row
			return nil
		}
	}
	w.edited = append(w.edited, row)
	return nil
}

// prepareBoundTodo settles the links and direction of row before its transaction: both can read the store.
func (s *Service) prepareBoundTodo(ctx context.Context, row *db.TodoRow) error {
	if row.PartOf != "" || len(row.After) > 0 {
		links, err := s.recheckPieces("", db.TodoEdit{PartOf: &row.PartOf, After: &row.After})
		if err != nil {
			return err
		}
		row.PartOf, row.After = *links.PartOf, *links.After
	}
	s.setCreatedDirection(ctx, row)
	return nil
}

func (w *todoTopologyWrite) createBoundTodo(ctx context.Context, row db.TodoRow, repositories *repository.CreateBindings, blockers todoBlockerBindings) error {
	if err := w.lockTodos(ctx, append([]string{row.PartOf}, row.After...)); err != nil {
		return err
	}
	if err := w.create(ctx, row, repositories); err != nil {
		return err
	}
	return blockers.write(ctx, w.blockers(), row.ID, &row.After, w.at)
}

func (s *Service) insertTaskTodo(ctx context.Context, row db.TodoRow, repositories *repository.CreateBindings, blockers todoBlockerBindings) (todobook.Todo, error) {
	if !blockers.needed(row.After) {
		return s.insertTodo(ctx, row, repositories)
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, err
	}
	if f := s.pieceWriteHook; f != nil && row.PartOf != "" {
		f(row.ID)
	}
	prepare := func() error { return s.prepareBoundTodo(ctx, &row) }
	updated, err := s.writeTodoTopology(ctx, append([]string{row.PartOf}, row.After...), prepare, func(w *todoTopologyWrite) error {
		return w.createBoundTodo(ctx, row, repositories, blockers)
	})
	if err != nil {
		return todobook.Todo{}, err
	}
	return updated[0], nil
}

func (s *Service) insertToolTodo(ctx context.Context, row db.TodoRow, plan db.TodoEdit, bindings *repository.CreateBindings, blockers todoBlockerBindings) (todobook.Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, false, err
	}
	if _, transactional := s.store().(topology.Store); !transactional && s.todoDB() != nil && !blockers.needed(row.After) {
		// A single ordinary write still works with a store that has no multi-row transaction.
		todo, err := s.insertTodo(ctx, row, bindings)
		return todo, false, err
	}
	if f := s.pieceWriteHook; f != nil && row.PartOf != "" {
		f(row.ID)
	}
	var duplicate todobook.Todo
	var found bool
	prepare := func() error {
		if duplicate, found = s.openTodoLike(row.Title, row.Kind, plan); found {
			return nil
		}
		return s.prepareBoundTodo(ctx, &row)
	}
	updated, err := s.writeTodoTopology(ctx, append([]string{row.PartOf}, row.After...), prepare, func(w *todoTopologyWrite) error {
		if found {
			if err := w.lockTodos(ctx, []string{duplicate.ID}); err != nil {
				return err
			}
			return checkTodoCreateRetry(ctx, w.listBlockers, duplicate, row, bindings, blockers)
		}
		return w.createBoundTodo(ctx, row, bindings, blockers)
	})
	if err != nil {
		return todobook.Todo{}, false, err
	}
	if found {
		return duplicate, true, nil
	}
	return updated[0], false, nil
}

func checkTodoCreateRetry(ctx context.Context, list func(context.Context, string) ([]db.TodoBlockerRow, error), t todobook.Todo, requested db.TodoRow, bindings *repository.CreateBindings, blockers todoBlockerBindings) error {
	return topology.CheckCreateRetry(ctx, list, todobook.RowFromTodo(t), requested, bindings, blockers)
}
