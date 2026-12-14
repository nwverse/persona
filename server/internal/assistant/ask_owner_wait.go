package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// registerAskUserOwnerWait records that a task-bound ask_user card is the owner wait for task todoID. The stall/idle
// clocks treat a non-nil Waits as an owner wait (routineSupervisionSuppressed and the stuck watch), so the worker is
// not re-nagged while the card is pending. Stronger owner-wait states (user_check / pending_review / needs_user) keep
// their own semantics and are not overwritten.
func (s *Service) registerAskUserOwnerWait(ctx context.Context, todoID, interactionID, reason string) {
	if todoID == "" || interactionID == "" {
		return
	}
	now := time.Now().UTC()
	if _, _, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		if v.State == reviewUserCheck || v.State == reviewPending || v.State == reviewNeedsUser {
			return false
		}
		if v.Waits != nil {
			// The same card is already recorded; a different wait (including a judge-owned wait without a card)
			// wins rather than being silently replaced.
			return false
		}
		work := now
		if !v.UpdatedAt.IsZero() {
			work = v.UpdatedAt
		}
		v.Waits = &OwnerWait{Work: work, At: now, Reason: clip(oneLine(reason), 200), InteractionID: interactionID}
		return true
	}); err != nil {
		s.logf("task %s: register ask_user owner wait %s: %v", todoID, interactionID, err)
	}
}

// clearAskUserOwnerWait ends the owner wait exactly when the answered card is the one bound to it. It reports whether
// a wait was cleared. Dismissals and failed cards do not clear it (the card may be re-asked or expire into a to-do).
func (s *Service) clearAskUserOwnerWait(ctx context.Context, ix proto.Interaction, r proto.Resolution) bool {
	if ix.ToolName != "ask_user" || ix.ID == "" || r.Dismiss || r.Cancel || len(r.Answers) == 0 {
		return false
	}
	todoID := string(ix.TodoID)
	if todoID == "" {
		return false
	}
	cleared := false
	if _, _, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		if v.Waits == nil || v.Waits.InteractionID != ix.ID {
			return false
		}
		v.Waits = nil
		cleared = true
		return true
	}); err != nil {
		s.logf("task %s: clear ask_user owner wait %s: %v", todoID, ix.ID, err)
		return false
	}
	return cleared
}

// bindExplicitAskTodo validates the model-supplied todo_id for an ask_user card. It returns the open task the caller
// may bind the card to: the task's reviewer/supervisor, or an active agent session working on the task itself. An
// unknown, closed or unrelated id is ignored (ordinary ask_user behavior) rather than blocking the question, matching
// the field's long-standing "never grants access" contract.
func (s *Service) bindExplicitAskTodo(ctx context.Context, callerMachine, callerSession, explicit string) (string, bool) {
	id := strings.TrimSpace(explicit)
	if id == "" {
		return "", false
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", false
	}
	t, ok := s.todoNow(id)
	if !ok || t.DoneAt != nil || t.Cancelled() || t.Supervision == nil {
		return "", false
	}
	if s.canReviewLedger(ctx, callerSession, t, t.Supervision) {
		return id, true
	}
	for _, a := range t.Agents {
		if a.SessionID == callerSession && a.MachineID == callerMachine && a.active() {
			return id, true
		}
	}
	return "", false
}
