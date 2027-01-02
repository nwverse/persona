package assistant

import (
	"context"
	"strings"
	"time"
)

func (s *Service) noteOwnerInstruction(ctx context.Context, ref SessionRef, text, source, clientMsgID string, at time.Time) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t, ok := s.taskOf(ctx, ref.MachineID, ref.SessionID)
	if !ok || t.Supervision == nil {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	changed, err := s.book().RecordOwnerInstruction(ctx, t.ID, ref.MachineID, ref.SessionID, source, clientMsgID, text, at, s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		s.logf("task %s: owner instruction: %v", t.ID, err)
		return
	}
	if changed {
		s.todosChanged(ctx)
	}
}

func (s *Service) notePersonaAssignment(ctx context.Context, machine, session string, at time.Time) {
	t, ok := s.taskOf(ctx, machine, session)
	if !ok || t.Supervision == nil {
		return
	}
	changed, err := s.book().RecordAssignment(ctx, t.ID, machine, session, at, s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		s.logf("task %s: Persona assignment: %v", t.ID, err)
		return
	}
	if changed {
		s.todosChanged(ctx)
	}
}
