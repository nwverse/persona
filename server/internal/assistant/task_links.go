package assistant

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

func (s *Service) writeTaskLinkError(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	var inputErr taskapp.LinkInputError
	var repositoryErr repository.Problem
	switch {
	case errors.As(err, &inputErr):
		apierr.Write(w, http.StatusBadRequest, inputErr)
	case errors.Is(err, taskapp.ErrLinkManaged):
		apierr.WriteCode(w, http.StatusConflict, "task_link_managed", err)
	case errors.Is(err, s.todosUnavailable()), errors.Is(err, taskapp.ErrInboxUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, s.todosUnavailable())
	case errors.Is(err, db.ErrTodoNotFound):
		writeTaskNotFound(w)
	case errors.Is(err, pgx.ErrNoRows):
		apierr.WriteCode(w, http.StatusNotFound, "task_link_not_found", errors.New("task link not found"))
	case errors.As(err, &repositoryErr):
		s.writeTaskRepositoriesError(w, err)
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		apierr.WriteCode(w, http.StatusConflict, "task_link_exists", errors.New("the task already has this link"))
	case pgErr != nil && pgErr.Code == "23503":
		writeTaskNotFound(w)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}
