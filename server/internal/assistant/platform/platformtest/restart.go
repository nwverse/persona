package platformtest

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/db"
	"slices"
	"sync"
	"time"
)

// RestartTodos shares task state between successive managers in tests.
type RestartTodos struct {
	mu        *sync.Mutex
	todos     map[string]db.TodoRow
	agents    []db.TodoAgentRow
	decisions []db.TodoDecisionRow
}

func NewRestartTodos(mu *sync.Mutex, rows map[string]db.TodoRow) *RestartTodos {
	return &RestartTodos{mu: mu, todos: rows}
}

func (s *RestartTodos) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, r := range s.todos {
		out = append(out, r)
	}
	return out, nil
}

func (s *RestartTodos) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (s *RestartTodos) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *RestartTodos) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (s *RestartTodos) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (s *RestartTodos) CreateTodo(_ context.Context, r db.TodoRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos[r.ID] = r
	return nil
}

func (s *RestartTodos) EditTodo(_ context.Context, id string, edit db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.todos[id]
	if !ok {
		return nil, nil
	}
	if edit.Title != nil {
		r.Title = *edit.Title
	}
	if edit.DirectionID != nil {
		r.DirectionID, r.DirectionStored = *edit.DirectionID, true
	}
	if edit.Notes != nil {
		r.Notes = *edit.Notes
	}
	if edit.Done != nil {
		if *edit.Done {
			t := updatedAt
			r.DoneAt = &t
		} else {
			r.DoneAt = nil
		}
	}
	r.UpdatedAt = updatedAt
	s.todos[id] = r
	return &r, nil
}

func (s *RestartTodos) DeleteTodo(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.todos, id)
	s.agents = slices.DeleteFunc(s.agents, func(a db.TodoAgentRow) bool { return a.TodoID == id })
	return nil
}

func (s *RestartTodos) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = append(s.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, LinkedAt: linkedAt, Title: title, Cwd: cwd, Agent: agent,
		StartError: startError, Source: source, Via: via,
	})
	return nil, nil
}

func (s *RestartTodos) UpdateTodoAgentSnapshot(_ context.Context, machineID, sessionID, title, startError string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			if title != "" {
				s.agents[i].Title = title
			}
			s.agents[i].StartError = startError
		}
	}
	return nil
}

func (s *RestartTodos) InsertTodoDecision(_ context.Context, r db.TodoDecisionRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decisions = append(s.decisions, r)
	return true, nil
}

func (s *RestartTodos) ListTodoDecisions(_ context.Context, todoID string, _ bool) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, d := range s.decisions {
		if d.TodoID == todoID {
			out = append(out, d)
		}
	}
	return out, nil
}

func (st *RestartTodos) FailTodo(_ context.Context, id, startError string, at time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.todos[id]
	if !ok {
		return nil, nil
	}
	r.DoneAt = &at
	r.StartError = startError
	r.UpdatedAt = at
	st.todos[id] = r
	cp := r
	return &cp, nil
}

type QueueReleaseFault struct {
	*db.DB
	Failed bool
}

func (st *QueueReleaseFault) CompareTaskQueue(ctx context.Context, id string, index int, todoID string, before, after, placement json.RawMessage, run *db.TodoRun, at time.Time, gate *db.TodoDispatchGate) (bool, error) {
	if !st.Failed {
		st.Failed = true
		return false, errors.New("temporary queue write failure")
	}
	return st.DB.CompareTaskQueue(ctx, id, index, todoID, before, after, placement, run, at, gate)
}
