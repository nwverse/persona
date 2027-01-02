package assistant

import (
	"context"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

func (p personalTodoPort) Delegate(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodoDelegation, error) {
	if err := p.load(ctx); err != nil {
		return modapi.PersonalTodoDelegation{}, err
	}
	store := p.s.personalStore()
	if store == nil {
		return modapi.PersonalTodoDelegation{}, modapi.ErrPersonalTodoUnavailable
	}
	s := p.s
	result, created, err := s.book().DelegatePersonal(ctx, id, todobook.NewPersonalDelegateDeps(todobook.WithPersonalDelegateDepsStore(store), todobook.WithPersonalDelegateDepsProject(func(ctx context.Context, current todobook.Todo) (modapi.PersonalTodo, error) {
		return p.projectOne(ctx, current, nil)
	}), todobook.WithPersonalDelegateDepsNewTaskRow(func(ctx context.Context, item modapi.PersonalTodo) db.TodoRow {
		caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
		origin := caller.conversation
		if origin == "" {
			origin = s.settings(ctx).Main
		}
		task := s.newTaskTodoRow(ctx, "todo_"+randomHex(8), item.Title, item.Notes, origin, "", "", "", "", "")
		task.ItemType = db.ItemTypeTask
		s.setCreatedDirection(ctx, &task)
		return task
	})),
	)
	if err != nil {
		if todobook.IsPersonalDelegateCommit(err) {
			return modapi.PersonalTodoDelegation{}, personalTodoError(err)
		}
		return modapi.PersonalTodoDelegation{}, err
	}
	if created {
		s.categoryAfterTodoWrite(ctx, string(result.TaskID))
		s.todosChanged(ctx)
	}
	return result, nil
}
