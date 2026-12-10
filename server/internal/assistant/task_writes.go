package assistant

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// handleTodoAndTask installs both public entries for one command. The handlers
// share validation, side effects and persistence, with the response at the edge.
func (s *Service) handleTodoAndTask(todo, task string, fn http.HandlerFunc) {
	s.handle(todo, fn)
	s.handleTask(task, fn)
}

func (s *Service) handleTask(pattern string, fn http.HandlerFunc) {
	if assistantwire.IsTaskItemRoute(pattern) {
		fn = s.taskScoped(fn)
	}
	s.handle(pattern, routes.WithKernel(s.tasksKernelEnabled, fn))
}

func taskItemRequest(r *http.Request) bool {
	return assistantwire.IsTaskItemRoute(r.Pattern)
}

func (s *Service) taskScoped(next http.HandlerFunc) http.HandlerFunc {
	return s.todoScopedWith(next, func(w http.ResponseWriter, r *http.Request, id string, kept bool) bool {
		if !kept {
			writeTaskNotFound(w)
			return false
		}
		return s.taskShownToExtension(r.Context(), w, id)
	})
}

func (s *Service) putTaskQuiet(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return
	}
	var in struct {
		Quiet *bool `json:"quiet"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.Quiet == nil {
		apierr.Write(w, http.StatusBadRequest, errors.New("quiet is required"))
		return
	}
	ctx := r.Context()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, s.todosUnavailable())
		return
	}
	written, err := s.editTaskWritten(ctx, r.PathValue("id"), db.TodoEdit{Quiet: in.Quiet})
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		writeTaskNotFound(w)
	case err != nil:
		todoErr(w, err)
	default:
		apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: written})
	}
}

func writeTaskItemNotFound(w http.ResponseWriter, r *http.Request) {
	if taskItemRequest(r) {
		writeTaskNotFound(w)
		return
	}
	apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
}

// ownerTaskID gates the same records as Core detail: full credentials may
// inspect and change private links and prerequisites on their own Manager.
func (s *Service) ownerTaskID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return "", false
	}
	id := r.PathValue("id")
	found, err := s.taskFound(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, s.todosUnavailable())
		return "", false
	}
	if !found {
		writeTaskNotFound(w)
		return "", false
	}
	return id, true
}

func taskCapabilities() []string {
	return []string{assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes,
		assistantwire.CapabilityTaskWriteRoutes, assistantwire.CapabilityTaskInbox, assistantwire.CapabilityTaskSearch}
}
