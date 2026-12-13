package assistant

import (
	"context"
	"errors"
)

// The machine handoff's root side (machine_handoff.go): what moving agents to another computer reads of the to-do
// book, the main conversation, the to-do handoff and the Service's wake channel, all of which stay in the root.

// handoffTodo is the open to-do machine's agent session works on, when a batch move may carry it
// (machineHandoffOwnsAgent): its id and title.
func (s *Service) handoffTodo(machine, session string) (id, title string, ok bool) {
	t, ok := s.openTodoOfAgent(machine, session)
	if !ok || !machineHandoffOwnsAgent(t, machine, session) {
		return "", "", false
	}
	return t.ID, t.Title, true
}

// handoffTodosLoaded loads the to-do book; its error is the one the route answers with.
func (s *Service) handoffTodosLoaded(ctx context.Context) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return errTodosUnavailable
	}
	return nil
}

// executeHandoff moves to-do todoID's agent from source to computer target as the owner's handoff with operation
// opID: the handoff and the error code it ended with.
func (s *Service) executeHandoff(ctx context.Context, todoID, opID, target string, source SessionRef) (*TodoContextHandoff, string, error) {
	h, _, code, err := s.executeOwnerTodoHandoff(ownerStart(ctx), todoID, todoHandoffPostRequest{
		OperationID: opID, Machine: target, expectedSource: source,
	})
	return h, code, err
}

// machineHandoffWakeup is the Service's channel that wakes the handoffs' loop.
func (s *Service) machineHandoffWakeup() chan struct{} { return s.machineHandoffWake }

func (s *Service) handoffMain(ctx context.Context) (string, error) {
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	// Reserve the main chat on a fresh installation without sending a turn to its model.
	if _, err := s.startMainLocked(ctx, StartParams{}); err != nil {
		return "", err
	}
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	return "", errors.New("main conversation was not saved")
}

// The single-Agent handoff stops every active predecessor of a to-do. A batch selection authorizes moving only
// the Agent named by that row, so a missing, closed or newly shared binding requires a fresh choice.
func machineHandoffOwnsAgent(todo Todo, machine, session string) bool {
	if todo.DoneAt != nil {
		return false
	}
	found := false
	for _, agent := range todo.Agents {
		if !agent.active() {
			continue
		}
		if found || agent.MachineID != machine || agent.SessionID != session {
			return false
		}
		found = true
	}
	return found
}
