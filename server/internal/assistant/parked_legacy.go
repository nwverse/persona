package assistant

import (
	"context"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// reconcileLegacyOwnerPriority makes an old owner choice visible without reconstructing a question. Missing
// details go through undecidableSignal in this watch; actual owner evidence, including a failed read/write, wins.
func (s *Service) reconcileLegacyOwnerPriority(ctx context.Context, t todobook.Todo, ownerEvidencePending bool) todobook.Todo {
	r := t.Supervision.LegacyOwnerPriorityReview()
	if t.DoneAt != nil || r == nil {
		return t
	}
	if t.Supervision.State == todobook.ReviewParked && r.Decided == "" && !ownerEvidencePending {
		out, _, err := s.book().ReconcileLegacyOwnerPriority(ctx, t.ID, r.At, s.supervisionDB(), s.todoDB() != nil)
		if err == nil {
			s.ledgerCommitEffects(ctx, t.ID, out)
			s.notifyLedgerProgress(out.Progress())
		}
		if err != nil {
			s.logf("task %s: reconcile legacy owner-priority wait: %v (retried by the watch)", t.ID, err)
		}
	}
	if current, ok := s.book().Now(t.ID); ok {
		return current
	}
	return t
}
