package assistant

import (
	"context"
	"errors"
	"net/http"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The owner's restore and Someday (#10226, docs/assistant/todos.md "Restores and Someday"), kept on the to-do so every
// device agrees, as seen is (todo_seen.go). Restore brings a to-do back from Inactive: restored_at is activity for its
// status only. Someday puts an open to-do off until someday_until (db.SomedayNoDate: no date); reopening or retrying it,
// starting a plan that takes it over, handing it to an Agent or resuming its Agent takes it out again (db.TodoEdit.Apply,
// db.RetryTodo, db.TakeTodoRun, db.LinkTodoAgentHandedOver, takeUpResumed). Neither mark is an edit: updated_at stays, as it does for seen.
// The refusals carry stable codes, so a client tells them from a route an older hub lacks (404 not_found there too).

// publishMark tells the root side effects of a mark written in the book: the same row effects as any other publish,
// then the other devices refetching the list. The book owns the write boundary and the stored row.
func (s *Service) publishMark(ctx context.Context, effects todobook.RowEffects, applied bool) (todobook.Todo, error) {
	if !applied {
		return todobook.Todo{}, db.ErrTodoNotFound // deleted meanwhile
	}
	out := formatOwnedTodo(effects.Out())
	effects.SetOut(out)
	s.runTodoRowEffects(effects)
	s.todosChanged(ctx) // the other devices read the list again: it moves there too
	return out, nil
}

// restoreTodo records that the owner brought todo id back from Inactive now.
func (s *Service) restoreTodo(ctx context.Context, id string) (todobook.Todo, error) {
	return s.restoreTodoIn(ctx, nil, id)
}

// restoreTodoIn is restoreTodo written through personal when the caller knows the to-do is one; nil otherwise.
func (s *Service) restoreTodoIn(ctx context.Context, personal db.PersonalTodoStore, id string) (todobook.Todo, error) {
	if err := s.book().Warm(ctx, id); err != nil {
		return todobook.Todo{}, err
	}
	effects, applied, err := s.book().Restore(ctx, id, personal)
	if err != nil {
		return todobook.Todo{}, err
	}
	return s.publishMark(ctx, effects, applied)
}

// setTodoSomeday puts todo id off to Someday until until, or with nil takes it out; db.ErrTodoCompleted when until is
// not nil and the to-do is closed. A failed start counts as open here: it waits on the owner to retry or close it.
func (s *Service) setTodoSomeday(ctx context.Context, id string, until *time.Time) (todobook.Todo, error) {
	return s.setTodoSomedayIn(ctx, nil, id, until)
}

// setTodoSomedayIn is setTodoSomeday written through personal when the caller knows the to-do is one; nil otherwise.
func (s *Service) setTodoSomedayIn(ctx context.Context, personal db.PersonalTodoStore, id string, until *time.Time) (todobook.Todo, error) {
	if err := s.book().Warm(ctx, id); err != nil {
		return todobook.Todo{}, err
	}
	effects, applied, err := s.book().Someday(ctx, id, until, personal)
	if err != nil {
		return todobook.Todo{}, err
	}
	return s.publishMark(ctx, effects, applied)
}

// takeUpResumed takes the to-do a stopped Agent was resumed on out of Someday, once the Agent has its message (#39777):
// the link was made before the owner could say no, and linking again would date the work from after its start. The mark
// stays when it was put on since the send was asked for, or the to-do was closed or lost that Agent meanwhile.
func (s *Service) takeUpResumed(ctx context.Context, on resumeTodoUndo, basis todobook.SomedayBasis) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	effects, applied, err := s.book().TakeUpResumed(ctx, on.todoID, on.machineID, on.sessionID, basis)
	if err != nil {
		if !errors.Is(err, taskapp.ErrStaysPutOff) {
			s.logf("resume todo %s: out of Someday: %v", on.todoID, err)
		}
		return
	}
	if !applied {
		return
	}
	out := formatOwnedTodo(effects.Out())
	effects.SetOut(out)
	s.runTodoRowEffects(effects)
	s.todosChanged(ctx)
}

// markAllowed: the marks are for full credentials only, as seen is, once the to-dos are read; false when it answered.
func (s *Service) markAllowed(w http.ResponseWriter, r *http.Request) bool {
	return lifecycleapi.MarkAllowed(w, r, s.ensureTodosLoaded, errTodosUnavailable)
}

func (s *Service) todoMarkRoutes() {
	taskMark := func(mutate func(context.Context, string) (todobook.Todo, error)) http.HandlerFunc {
		return lifecycleapi.ServeTaskMark(s.markAllowed,
			func(id string) bool {
				current, ok := s.book().Now(id)
				return ok && taskapp.ClassifyTodo(todobook.RowFromTodo(current), false, readmodel.HasTaskWork(current, false)).HasTask()
			},
			func(ctx context.Context, id string) (assistantwire.TaskWritten, error) {
				t, err := mutate(ctx, id)
				if err != nil {
					return assistantwire.TaskWritten{}, err
				}
				return s.taskWritten(t), nil
			})
	}
	s.handleTask(assistantwire.RouteTaskRestored, taskMark(s.restoreTodo))
	s.handleTask(assistantwire.RouteTaskClearSomeday, taskMark(func(ctx context.Context, id string) (todobook.Todo, error) {
		return s.setTodoSomeday(ctx, id, nil)
	}))
	told := func(t todobook.Todo, err error) (any, error) { return t.Told(s.runCtx(), s.taskRunLinks), err }
	s.handle("PUT /api/v1/todos/{id}/restored", lifecycleapi.ServeMarkRestored(s.markAllowed, func(ctx context.Context, id string) (any, error) { return told(s.restoreTodo(ctx, id)) }))
	set := func(ctx context.Context, id string, until *time.Time) (any, error) {
		return told(s.setTodoSomeday(ctx, id, until))
	}
	s.handle("PUT /api/v1/todos/{id}/someday", lifecycleapi.ServeMarkSomeday(s.markAllowed, false, set))
	s.handle("DELETE /api/v1/todos/{id}/someday", lifecycleapi.ServeMarkSomeday(s.markAllowed, true, set))
}
