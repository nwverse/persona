package assistant

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The Core Task write routes' side of the root package: what the routes ask of the to-do book in narrow words, and
// the root's own part of the Core Task's writes and links, which reads and writes the to-do book under its locks: the
// task as written, the link routes and the inbox commands it installs through assistant/task/taskapp, and the root's
// side of taskapp's Host.

// taskShownToExtension says whether an extension may see task id, and writes its refusal when it may not: 404 as for
// a task that does not exist, 503 when the store cannot tell, and 503 todo_not_told_yet while it cannot be told yet.
func (s *Service) taskShownToExtension(ctx context.Context, w http.ResponseWriter, id string) bool {
	verdict, decided, err := s.extensionTodoVerdict(ctx, id, nil, nil)
	return !writeTaskSubjectRefusal(w, verdict, decided, err, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
}

// editTaskWritten applies e to task id and answers the task as written.
func (s *Service) editTaskWritten(ctx context.Context, id string, e db.TodoEdit) (assistantwire.TaskWritten, error) {
	t, err := s.editTodo(ctx, id, e)
	if err != nil {
		return assistantwire.TaskWritten{}, err
	}
	return s.taskWritten(t), nil
}

// taskFound says whether task id is in the to-do book, once the book is loaded.
func (s *Service) taskFound(ctx context.Context, id string) (bool, error) {
	_, found, err := s.todo(ctx, id)
	return found, err
}

// todosUnavailable is the error of a to-do book that could not be loaded (errTodosUnavailable).
func (s *Service) todosUnavailable() error { return errTodosUnavailable }

// writeTaskRepositoriesError writes a task's repositories error (taskRepositoriesError).
func (s *Service) writeTaskRepositoriesError(w http.ResponseWriter, err error) {
	taskRepositoriesError(w, err)
}

func (s *Service) taskWritten(t Todo) assistantwire.TaskWritten {
	written := assistantwire.TaskWritten{
		ID: assistantwire.TaskID(t.ID), Manager: s.taskManagerID(), Title: assistantwire.TaskTitle(t.Title),
		Notes: t.Notes, CreatedAt: t.CreatedAt.UTC(), UpdatedAt: t.UpdatedAt.UTC(), Quiet: t.Quiet,
		ExternalRun: taskview.ExternalRun(t.ExternalRun),
	}
	if t.DoneAt != nil {
		written.DoneAt = t.DoneAt.UTC()
	}
	if t.ReopenedAt != nil {
		written.ReopenedAt = t.ReopenedAt.UTC()
	}
	if t.SeenAt != nil {
		written.SeenAt = t.SeenAt.UTC()
	}
	return written
}

func (s *Service) writeTaskReply(w http.ResponseWriter, t Todo) {
	apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: s.taskWritten(t)})
}

// CommitInboxTask uses the same request topology lock and book publication as other task creation.
func (s *Service) CommitInboxTask(ctx context.Context, row db.TodoRow, commit func(context.Context, db.TodoRow) error) (assistantwire.TaskWritten, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.TaskWritten{}, taskapp.ErrInboxUnavailable
	}
	if row.DirectionID != "" {
		exists, err := s.externalDirectionExists(ctx, assistantwire.ExternalTargetID(row.DirectionID))
		if err != nil {
			return assistantwire.TaskWritten{}, taskapp.ErrInboxUnavailable
		}
		if !exists {
			return assistantwire.TaskWritten{}, taskapp.ErrInvalidPlacement
		}
	}
	s.todos.writing.Lock()
	defer func() {
		s.todos.writing.Unlock()
		if _, ok := s.todoNow(row.ID); ok {
			s.categoryAfterTodoWrite(ctx, row.ID)
		}
	}()
	if row.PartOf != "" {
		if _, err := s.checkPieces("", pieceEdit{PartOf: &row.PartOf}); err != nil {
			return assistantwire.TaskWritten{}, errors.Join(taskapp.ErrInvalidPlacement, err)
		}
	}
	s.setCreatedDirection(ctx, &row)
	if err := commit(ctx, row); err != nil {
		return assistantwire.TaskWritten{}, err
	}
	s.todos.mu.Lock()
	out := s.addTodoRowLocked(row)
	s.todos.mu.Unlock()
	return s.taskWritten(out), nil
}

// TaskInboxChanged invalidates the Task views and gives the durable delivery worker a turn.
func (s *Service) TaskInboxChanged(ctx context.Context, forward bool) {
	s.todosChanged(ctx)
	if forward {
		s.wakeExternalInbox()
	}
}

func (s *Service) taskLinkRoutes() {
	taskapp.NewLinks(s).Register(s.handleTask, s.ownerTaskID, s.writeTaskLinkError)
	taskapp.RegisterInbox(s.handleTask, fullRole, s)
}

func (s *Service) RepositoryTaskLinks(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, nil
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return nil, err
	}
	todo, _ := s.todoNow(id)
	var out []assistantwire.TaskLinkRecord
	for _, row := range set.Repositories {
		for _, link := range row.Links {
			out = append(out, repositoryTaskLinkRecord(row, link, todo))
		}
	}
	return out, nil
}

func (s *Service) listTaskLinks(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error) {
	return taskapp.NewLinks(s).List(ctx, id)
}

func (s *Service) saveTaskLink(ctx context.Context, id string, in assistantwire.TaskLinkInput, create bool) (assistantwire.TaskLinkRecord, error) {
	return taskapp.NewLinks(s).Save(ctx, id, in, create)
}

func (s *Service) deleteTaskLink(ctx context.Context, taskID, linkID string) error {
	return taskapp.NewLinks(s).Delete(ctx, taskID, linkID)
}
