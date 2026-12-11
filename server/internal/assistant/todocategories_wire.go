package assistant

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/todocategory"
)

// The to-do side of Smart Categories (docs/assistant/todos.md "Smart Categories"): a to-do as the categories read it,
// with the signals its rules match, which come from the to-do book, the Inbox and the to-do's repositories, and the
// categories the to-do lists and details show.

// categorizedTodoNow is to-do id as the categories read it; false when there is none.
func (s *Service) categorizedTodoNow(id string) (categorizedTodo, bool) {
	t, ok := s.todoNow(id)
	if !ok {
		return nil, false
	}
	return categorizedTodoRow{s: s, t: t}, true
}

// categorizedTodoRow is a copy of a to-do from the book, read for its category.
type categorizedTodoRow struct {
	s *Service
	t Todo
}

func (r categorizedTodoRow) Concern() bool { return r.t.isConcern() }

func (r categorizedTodoRow) Signals(ctx context.Context) (todocategory.Signals, error) {
	return r.s.todoCategorySignals(ctx, r.t)
}

func newTodoCategorySignals(title, project, source string, repositories []string, fromInbox bool) todocategory.Signals {
	return todocategory.NewSignals(title, project, source, repositories, fromInbox)
}

func (s *Service) todoCategorySignals(ctx context.Context, t Todo) (todocategory.Signals, error) {
	source := "manual"
	fromInbox := false
	var repositories []string
	if t.Source != nil || t.Origin != "" {
		source = "chat"
	}
	if t.InboxItem != "" {
		source, fromInbox = "inbox", true
		item, ok := s.workbenchItem(t.InboxItem)
		if !ok {
			var err error
			item, ok, err = s.storedInboxItem(ctx, t.InboxItem)
			if err != nil {
				return newTodoCategorySignals(t.Title, t.Project, source, repositories, fromInbox), err
			}
		}
		if ok && item.Source == "github" {
			source = "github"
			if inboxItemNumber(&item) != 0 {
				repo, _, _ := strings.Cut(item.Connector.Thread, "#")
				identity, err := repository.ParseReference("https://github.com/" + strings.TrimSpace(repo))
				if err == nil {
					repositories = append(repositories, identity.CanonicalURL)
				}
			}
		}
	}
	if store, ok := s.store().(todoRepositoryStore); ok {
		set, err := store.TodoRepositories(ctx, t.ID)
		if err != nil {
			return newTodoCategorySignals(t.Title, t.Project, source, repositories, fromInbox), err
		}
		for _, repo := range set.Repositories {
			if url := repo.SourceSnapshot.Identity.CanonicalURL; url != "" {
				repositories = append(repositories, url)
			}
		}
	}
	slices.Sort(repositories)
	repositories = slices.Compact(repositories)
	return newTodoCategorySignals(t.Title, t.Project, source, repositories, fromInbox), nil
}

func (s *Service) decorateTodoCategories(ctx context.Context, rows []listedTodo) bool {
	if s.todoCategoriesNeverSaved() {
		return true
	}
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	assignments, ok := s.todoCategoryProjection(ctx, ids)
	for i := range rows {
		rows[i].TodoCategoryAssignment = assignments[rows[i].ID]
	}
	return ok
}

func (s *Service) decorateTodoCategory(ctx context.Context, todo *Todo) {
	assignments, _ := s.todoCategoryProjection(ctx, []string{todo.ID})
	todo.TodoCategoryAssignment = assignments[todo.ID]
}
