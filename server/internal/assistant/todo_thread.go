package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/threadguard"
	"github.com/nwverse/persona/server/internal/db"
)

const threadFieldMax, threadTitleMax = threadguard.FieldMax, threadguard.TitleMax

func cleanThread(th db.TodoThread) (db.TodoThread, error) { return threadguard.CleanThread(th) }
func postable(d db.TodoDecisionRow) bool                  { return threadguard.Postable(d) }

// bindThread binds todo id to th (already clean) in place of the thread it had, and tells the apps unless it had
// exactly that one (nothing is written then: an agent calling again does not stir the apps up). guard, when given,
// sees the todo as it is under the lock that orders the writes and can refuse (its error is returned as it is).
// db.ErrTodoNotFound for an unknown todo, db.ErrThreadTaken when another todo holds the thread.
func (s *Service) bindThread(ctx context.Context, id string, th db.TodoThread, guard func(todobook.Todo) error) (todobook.Todo, error) {
	out, changed, err := s.writeThread(ctx, id, &th, guard)
	if err != nil {
		return todobook.Todo{}, err
	}
	if changed {
		s.todosChanged(ctx)
	}
	return out, nil
}

// unbindThread removes todo id's thread; the apps are told only when it had one.
func (s *Service) unbindThread(ctx context.Context, id string) (todobook.Todo, error) {
	out, changed, err := s.writeThread(ctx, id, nil, nil)
	if err != nil {
		return todobook.Todo{}, err
	}
	if changed {
		s.todosChanged(ctx)
	}
	return out, nil
}

// writeThread is the write behind bindThread (th given) and unbindThread (nil): store first, then memory, both under
// the lock that makes memory take the rows in the order the store committed them (the book's writer).
func (s *Service) writeThread(ctx context.Context, id string, th *db.TodoThread, guard func(todobook.Todo) error) (todobook.Todo, bool, error) {
	var persist func(time.Time) (bool, error)
	if st := s.todoDB(); st != nil {
		persist = func(at time.Time) (bool, error) {
			if th != nil {
				return true, st.SetTodoThread(ctx, id, *th, at)
			}
			return st.ClearTodoThread(ctx, id, at)
		}
	}
	out, changed, err := s.book().BindThread(ctx, id, th, guard, decisionNow, persist)
	if err != nil {
		return todobook.Todo{}, false, err
	}
	if changed {
		return formatOwnedTodo(out), true, nil
	}
	return formatTodo(out), false, nil
}

func (s *Service) todoThreadRoutes() {
	// PUT /api/v1/todos/{id}/thread: bind the todo to a chat thread {channel, chat_id, thread_id, title?}, replacing
	// the one it had.
	taskRoutesOf(s).HandleWave0Thread("PUT /api/v1/todos/{id}/thread", func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.threadTodo(w, r)
		if !ok {
			return
		}
		var in db.TodoThread
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		th, err := cleanThread(in)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		t, err := s.bindThread(r.Context(), id, th, nil)
		if err != nil {
			threadErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"todo": t.Told(r.Context(), s.taskRunLinks)})
	})

	// DELETE /api/v1/todos/{id}/thread: unbind it (a todo with no thread stays as it is).
	taskRoutesOf(s).HandleWave0Thread("DELETE /api/v1/todos/{id}/thread", func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.threadTodo(w, r)
		if !ok {
			return
		}
		t, err := s.unbindThread(r.Context(), id)
		if err != nil {
			threadErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"todo": t.Told(r.Context(), s.taskRunLinks)})
	})
}

// threadTodo is the request's todo id once the caller may write todos, the todos are loaded and it is one of them;
// otherwise it answers.
func (s *Service) threadTodo(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return "", false
	}
	if err := s.ensureTodosLoaded(r.Context()); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return "", false
	}
	id := r.PathValue("id")
	if _, ok := s.book().Now(id); !ok {
		apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
		return "", false
	}
	return id, true
}

func threadErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, db.ErrThreadTaken):
		apierr.Write(w, http.StatusConflict, err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// agentThreadTool runs todo_bind_thread for agent machine/session (#5279): it binds the open todo it works on to a
// chat thread. As with the decision tools the todo is the agent's own (an agent cannot name another's), and a todo
// that already has another thread keeps it: changing it is the user's call.
func (s *Service) agentThreadTool(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	if session == "" { // an older node names no session for these tools
		return "", errors.New("Persona could not tell which agent session is calling (the node on this machine may be older than the hub)")
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", errTodosUnavailable
	}
	var a struct {
		TodoID string `json:"todo_id"`
		db.TodoThread
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	t, ok := s.book().ActiveTodo([2]string{machine, session})
	if !ok {
		return "You are not working on an open todo: there is nothing to bind a thread to.", nil
	}
	if id := strings.TrimSpace(a.TodoID); id != "" && id != t.ID {
		return "", fmt.Errorf("you can only bind the todo you work on (%s), not %s", t.ID, id)
	}
	th, err := cleanThread(a.TodoThread)
	if err != nil {
		return "", err
	}
	_, err = s.bindThread(ctx, t.ID, th, func(cur todobook.Todo) error {
		if cur.Thread != nil && !sameThread(*cur.Thread, th) {
			return errors.New("this todo is already bound to another thread: changing it is the user's call, ask them")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	s.logf("todo %s: %s bound a thread", t.ID, short(session))
	return fmt.Sprintf("Bound todo %s to that thread (one thread per todo; a thread can belong to one todo only).", t.ID), nil
}

func sameThread(a, b db.TodoThread) bool { return threadguard.SameThread(a, b) }
