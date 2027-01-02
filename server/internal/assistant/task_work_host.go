package assistant

import (
	"context"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskwork "github.com/nwverse/persona/server/internal/assistant/task/work"
)

// workHost adapts the root Service to the narrow task/work Host port. The state owner never reaches back into the
// Service's task maps or locks; these are the few orchestration facts it runs beside its own state.
type workHost struct{ s *Service }

func (h workHost) Reopen(ctx context.Context, id string) error {
	err := h.s.reopenTodo(ctx, id)
	// The root-only settle hook runs at the original point, after the reopen write and before the held turn is taken
	// up. It stays out of the work Host interface; only root test code sets it.
	if f := h.s.sendsSettleHook; f != nil {
		f()
	}
	return err
}

func (h workHost) AllowSend(ctx context.Context, self string, t todobook.Todo) bool {
	return h.s.sendReopens(ctx, self, t)
}

func (h workHost) Call(ctx context.Context, machine, method string, params, out any) error {
	return h.s.call(ctx, machine, method, params, out)
}

func (h workHost) Followup(ctx context.Context, self, machine, session string) {
	h.s.noteTaskFollowup(ctx, self, machine, session)
}

func (h workHost) Directive(ctx context.Context, self, machine, session string, sentAt time.Time) {
	h.s.noteSupervisorDirective(ctx, self, machine, session, sentAt)
}

func (h workHost) Settle(ctx context.Context, machine, session, unheard string, unreachable *bool) taskwork.TurnSettle {
	return h.s.settleTurnReporting(ctx, machine, session, unheard, unreachable)
}

func (h workHost) RunCtx() context.Context { return h.s.runCtx() }

func (h workHost) BeginWork(ctx context.Context, t todobook.Todo, nativeLoop, keepReportedWait bool, recoveredEndAt time.Time, reserved ...time.Time) {
	h.s.taskWorks(ctx, t, nativeLoop, keepReportedWait, recoveredEndAt, reserved...)
}

func (h workHost) RefreshLogical() { h.s.logicalHistory().RefreshLogicalIndex() }

func (h workHost) EnsureLoaded(ctx context.Context) error { return h.s.ensureTodosLoaded(ctx) }

func (h workHost) OwnerWait(t todobook.Todo) bool { return h.s.handoffOwnerWait(t) }

func (h workHost) Canonical(machine string) string { return h.s.canonical(machine) }

// commitWorkReview runs the close pre-effects outside the work completion lock, commits the review through the owner
// (which holds C around the book write), and publishes the detached ledger, review and progress effects after the
// locked section returns.
func (s *Service) commitWorkReview(ctx context.Context, in todobook.ReviewInput) (todobook.ReviewOutcome, error) {
	if in.Close() != nil {
		if in.Close().Accepted() {
			if err := s.outboundCompletionError(ctx, in.ID()); err != nil {
				return todobook.ReviewOutcome{}, err
			}
		}
		s.fleet.list.LoadSeen(ctx, activityHost{s: s})
		_ = s.loadTaskActivity(ctx)
	}
	out, err := s.tasks.work.CommitReview(ctx, in)
	if err != nil {
		return out, err
	}
	if !out.Closed() {
		s.ledgerCommitEffects(ctx, in.ID(), out.Published())
	}
	s.book().PublishReview(ctx, out, s)
	if ev := out.Progress(); ev.Valid() {
		s.notifyInboxTaskProgress(ev)
	}
	return out, nil
}

// publishHandoffResult applies the ledger/progress effects and the handoff result signal after a work handoff call
// returns, outside the review and completion locks.
func (s *Service) publishHandoffResult(ctx context.Context, id string, res taskwork.HandoffResult) {
	for _, prior := range res.Preceding() {
		s.ledgerCommitEffects(ctx, id, prior.Ledger())
		if ev := prior.Progress(); ev.Valid() {
			s.notifyInboxTaskProgress(ev)
		}
	}
	s.ledgerCommitEffects(ctx, id, res.Ledger())
	if ev := res.Progress(); ev.Valid() {
		s.notifyInboxTaskProgress(ev)
	}
	if handoff := res.Handoff(); handoff != nil {
		s.signal(handoffResultSignal(id, handoff))
	}
}
