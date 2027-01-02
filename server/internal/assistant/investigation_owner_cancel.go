package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

func listTodoDecisions(ctx context.Context, s *Service, id string) ([]db.TodoDecisionRow, error) {
	return lifecycleapi.LiveDecisions(ctx, s.todoDB(), id, errNoDecisionStore)
}

func followUpSourceRows(s *Service, id string) ([]db.TodoSupervisionRow, bool) {
	received := s.investigationReceivedFindings(id)
	if len(received) == 0 {
		return nil, false
	}
	pids := make([]string, 0, len(received))
	for _, r := range received {
		pids = append(pids, r.ParentID())
	}
	missing := false
	sources := lifecycleapi.CollectUniqueSourceRows(pids, func(pid string) (db.TodoSupervisionRow, bool) {
		if p, ok := s.book().Now(pid); ok && p.Supervision != nil {
			return p.Supervision.Row(p.ID), true
		}
		missing = true
		return db.TodoSupervisionRow{}, false
	})
	return sources, !missing && len(sources) > 0
}

func verifyOwnerCancelIntentScope(s *Service, childID string, d db.TodoDecisionRow) error {
	if !taskapp.HasOwnerCancelIntentPrefix(d) {
		return nil
	}
	sources, ok := followUpSourceRows(s, childID)
	if !ok {
		return taskapp.ErrOwnerCancelRecovery
	}
	return taskapp.VerifyOwnerCancelIntentScope(d, childID, sources)
}

// ownerCancellationDecision verifies an existing owner answer. The supervisor
// supplies the exact decision it interprets as cancelling this follow-up; notes
// and agent-created decisions cannot substitute for the owner's recorded choice.
func (s *Service) ownerCancellationDecision(ctx context.Context, t todobook.Todo, id string) (db.TodoDecisionRow, error) {
	rows, err := listTodoDecisions(ctx, s, t.ID)
	if err != nil {
		return db.TodoDecisionRow{}, err
	}
	if d, ok := taskapp.FindOwnerCancellationDecision(rows, t.ID, id, askDecisionPrefix, timeKeyLayout, t.CreatedAt, t.ReopenedAt,
		func(d db.TodoDecisionRow) bool { return s.verifiedChatCancellation(ctx, t, d) },
		func(d db.TodoDecisionRow) bool {
			ask, ok := s.accept.Ask(t.ID)
			return ok && taskapp.OwnerCancelAskMatches(ask.Conclusion, ask.Outcome, ask.AskedAt, ask.AcceptedAt,
				ask.ByDefault, ask.ByAssistant, ask.BySupervisor, ask.Superseded,
				ask.Chosen, ask.Response, string(ask.TextDelivery), ask.Recommend, ask.Reason, ask.Stale(taskFacts(t)), d)
		}); ok {
		if err := verifyOwnerCancelIntentScope(s, t.ID, d); err != nil {
			return db.TodoDecisionRow{}, err
		}
		return d, nil
	}
	return db.TodoDecisionRow{}, errors.New("owner_cancel_decision_id needs a current owner answer on this follow-up; an agent note or an unverified manual entry is not an owner cancellation")
}

func (s *Service) ownerAbandonedFollowUp(ctx context.Context, target todobook.Todo, f todobook.RecordedFinding) bool {
	if d, ok := f.OwnerAbandonments[target.ID]; ok {
		rows, err := listTodoDecisions(ctx, s, target.ID)
		return err == nil && taskapp.OwnerAbandonedDecisionActive(d, rows, f.ReportedAt, target.ReopenedAt)
	}
	return false
}

type deletedAbandonmentHost struct{ s *Service }

func (h deletedAbandonmentHost) DeletedAbandonmentParents(childID string) []string {
	var parents []string
	for _, r := range h.s.investigationReceivedFindings(childID) {
		parents = append(parents, r.ParentID())
	}
	return parents
}

func (h deletedAbandonmentHost) DeletedAbandonmentDecisions(ctx context.Context, childID string) ([]db.TodoDecisionRow, error) {
	return listTodoDecisions(ctx, h.s, childID)
}

func (h deletedAbandonmentHost) DeletedAbandonmentAllowed(parent, child todobook.Todo, finding todobook.RecordedFinding) bool {
	return findingActionMet(child.Supervision, finding.Next) || followUpFact(h.s, parent, child).CompletedMet(finding.Next)
}

type followUpAbandonmentHost struct{ s *Service }

func (h followUpAbandonmentHost) CheckFollowUpAbandonment(parent, child todobook.Todo, self, takeoverSupervisor string, decision db.TodoDecisionRow, _ time.Time) (bool, error) {
	if verifyOwnerCancelIntentScope(h.s, child.ID, decision) != nil {
		return false, nil
	}
	parentAllowed := h.s.canReviewLedger(context.Background(), self, parent, parent.Supervision) ||
		parent.DoneAt != nil && h.s.canReviewLedger(context.Background(), self, child, child.Supervision) ||
		takeoverSupervisor != "" && h.s.isMain(context.Background(), self) && parent.Supervision != nil && parent.Supervision.Supervisor == takeoverSupervisor
	return h.s.canReviewLedger(context.Background(), self, child, child.Supervision) &&
		(child.ReopenedAt == nil || !decision.CreatedAt.Before(child.ReopenedAt.Truncate(time.Microsecond))) && parentAllowed, nil
}

func (s *Service) recordFollowUpAbandonment(ctx context.Context, self string, t todobook.Todo, decisionID string) error {
	current, ok := s.book().Now(t.ID)
	if !ok || !s.canReviewLedger(ctx, self, current, current.Supervision) {
		return errors.New("only the follow-up's current supervisor may record owner cancellation")
	}
	t = current
	received := s.investigationReceivedFindings(t.ID)
	if len(received) == 0 {
		return errors.New("owner_cancel_decision_id applies to a received investigation follow-up")
	}
	if t.Cancelled() {
		var recorded db.TodoDecisionRow
		allRecorded := true
		for _, r := range received {
			existing := r.Finding().OwnerAbandonments[t.ID]
			if existing.ID == "" {
				allRecorded = false
				continue
			}
			if existing.ID != decisionID || !s.ownerAbandonedFollowUp(ctx, t, r.Finding()) {
				return errors.New("the recorded owner cancellation no longer matches this follow-up")
			}
			recorded = existing
		}
		if allRecorded && recorded.ID == decisionID {
			if err := verifyOwnerCancelIntentScope(s, t.ID, recorded); err != nil {
				return err
			}
			return nil
		}
	}
	d, err := s.ownerCancellationDecision(ctx, t, decisionID)
	if err != nil {
		return err
	}
	takeoverParents := map[string]string{}
	for _, r := range received {
		parent, ok := s.book().Now(r.ParentID())
		if !ok {
			return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID())
		}
		if !s.canReviewLedger(ctx, self, parent, parent.Supervision) && !(parent.DoneAt != nil && s.canReviewLedger(ctx, self, t, t.Supervision)) {
			sup, allowed := s.findingsTakeoverSupervisor(ctx, self, parent)
			if !allowed {
				return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID())
			}
			takeoverParents[r.ParentID()] = sup
		}
		if d.CreatedAt.Before(r.Finding().ReportedAt.Truncate(time.Microsecond)) {
			return errors.New("the owner decision predates the received finding")
		}
	}
	for _, r := range received {
		takeoverSup := takeoverParents[r.ParentID()]
		out, _, changed, err := s.book().RecordFollowUpAbandonment(ctx, r.ParentID(), d, r, self, t, takeoverSup,
			followUpAbandonmentHost{s: s}, s.supervisionDB(), s.todoDB() != nil)
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("the source finding changed; read its current binding before cancelling")
		}
		s.ledgerCommitEffects(ctx, r.ParentID(), out)
		s.notifyLedgerProgress(out.Progress())
	}
	return nil
}

func recoverOwnerCancelTodo(ctx context.Context, s *Service, id, reason string, expectedVersion *int64, decisionID string, remove, checkManualClose bool) (todobook.Todo, error) {
	h := &ownerCancelRecoveryHost{ctx: ctx, s: s, id: id, remove: remove}
	return s.book().RecoverOwnerCancel(ctx, todobook.NewOwnerCancelRequest(todobook.WithOwnerCancelRequestID(id), todobook.WithOwnerCancelRequestReason(reason), todobook.WithOwnerCancelRequestExpectedVersion(expectedVersion), todobook.WithOwnerCancelRequestDecisionID(decisionID), todobook.WithOwnerCancelRequestAskPrefix(askDecisionPrefix), todobook.WithOwnerCancelRequestTimeLayout(timeKeyLayout), todobook.WithOwnerCancelRequestRemove(remove), todobook.WithOwnerCancelRequestCheckManualClose(checkManualClose), todobook.WithOwnerCancelRequestStore(s.store()), todobook.WithOwnerCancelRequestHasDB(s.todoDB() != nil)),
		h)
}

// ownerCancelRecoveryHost keeps the root's acceptance, investigation and notification facts out of the book's lock.
type ownerCancelRecoveryHost struct {
	ctx          context.Context
	s            *Service
	id           string
	remove       bool
	staleChecked []todobook.TodoAgent
	staleGone    bool
}

func (h *ownerCancelRecoveryHost) PrepareOutsideCancel(ctx context.Context, id string, remove bool) (todobook.Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error) {
	s := h.s
	if err := cmp.Or(s.ensureTodosLoaded(ctx), s.book().Warm(ctx, id)); err != nil {
		return todobook.Todo{}, nil, nil, nil, nil, err
	}
	cur, rel, com, rb, not, err := prepareOutsideCancel(ctx, s, id, remove)
	if err == nil && remove {
		h.staleChecked, h.staleGone = s.probeConfirmedStaleWorkers(ctx, cur)
	}
	return cur, rel, com, rb, not, err
}

func (h *ownerCancelRecoveryHost) EvalManualClose(base todobook.Todo) (string, bool, error) {
	return evalManualClose(h.ctx, h.s, h.id, base, false)
}

func (h *ownerCancelRecoveryHost) CheckOutward(base todobook.Todo) error {
	s := h.s
	if err := s.investigationParentDeleteError(h.ctx, base); err != nil {
		return err
	}
	if base.Supervision != nil && base.Supervision.Investigation != nil && base.Supervision.Investigation.Version != 0 {
		return s.investigationTransitionErrorWithProbe(h.ctx, base, base.Supervision, nil, h.staleChecked, h.staleGone)
	}
	return nil
}

func (h *ownerCancelRecoveryHost) LoadCancelRows(base todobook.Todo) (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error) {
	ctx, s, id := h.ctx, h.s, h.id
	decisions, err := listTodoDecisions(ctx, s, id)
	if err != nil {
		return db.TodoRow{}, nil, nil, nil, nil, err
	}
	ask, askOK := s.accept.Ask(id)
	askRaw, err := lifecycleapi.MarshalOptionalJSON(ask, askOK)
	if err != nil {
		return db.TodoRow{}, nil, nil, nil, nil, err
	}
	var childSup *db.TodoSupervisionRow
	if base.Supervision != nil {
		r := base.Supervision.Row(id)
		childSup = &r
	}
	sources, ok := followUpSourceRows(s, id)
	if !ok {
		return db.TodoRow{}, nil, nil, nil, nil, db.ErrTodoSupervisionChanged
	}
	return todobook.RowFromTodo(base), childSup, decisions, askRaw, sources, nil
}

func (h *ownerCancelRecoveryHost) DeleteRolePipeline(ctx context.Context, id string) {
	h.s.deleteRolePipeline(ctx, id)
}

func (h *ownerCancelRecoveryHost) AfterCancel(ctx context.Context, cur todobook.Todo, row *db.TodoRow, reason string, now time.Time, published todobook.OwnerCancelPublishResult, remove bool) todobook.Todo {
	s, id := h.s, h.id
	if remove {
		afterDeletedTodo(ctx, s, published.Gone(), id, true)
		afterTodoRemoved(ctx, s, cur)
		return cur
	}
	effects, out := published.Row(), todobook.Todo{}
	if published.Applied() {
		out = formatOwnedTodo(effects.Out())
		effects.SetOut(out)
		s.runTodoRowEffects(effects)
	}
	s.todosChanged(ctx)
	finishCancelledTodo(ctx, s, cur, out, *row, reason, effects.DoneKeys(), published.Applied(), published.Applied() && effects.Before().DoneAt == nil, now)
	return out
}
