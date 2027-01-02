package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// ownerApproved reports whether the owner started t themselves or granted its launch, on a card that named its mode.
func (t *PlanTask) ownerApproved() bool {
	return t.OwnerStarted || t.PermissionConfirmation != nil || t.ExecutionDecisionID != ""
}

func (s *Service) ownerApprovedTodo(ctx context.Context, t todobook.Todo) bool {
	p, i, err := s.findPlanAssignment(ctx, t, nil)
	return err != nil || p == nil && t.PlanID != "" || p != nil && p.Tasks[i].ownerApproved()
}

// trustsReviews is rolepipeline.TrustsReviews for a pipeline of conversation.
func (s *Service) trustsReviews(ctx context.Context, conversation, inboxItem string, starting bool) bool {
	outside := inboxItem != "" || conversation == conversationhistory.OriginInbox || requestrole.Visitor(ctx) != "" || s.visitor(ctx, "", conversation) != ""
	return rolepipeline.TrustsReviews(outside, conversation != "", starting, func() (bool, bool, string) {
		machine := s.conversationMachine(ctx, conversation, "")
		r := s.callerRestrictions(ctx, s.canonical(machine), conversation)
		ceiling, _ := s.callerCapabilityCeiling(ctx, machine, conversation, true)
		return r.guest || r.external || r.failed, r.waking || r.tainted, ceiling
	})
}

// trustsTaskReviews is trustsReviews for the conversation and the inbox item t's to-do has, or gets when it is created.
func (s *Service) trustsTaskReviews(ctx context.Context, t *PlanTask) bool {
	todo, _ := s.book().Now(firstNonEmpty(t.TodoID, t.ReuseTodo))
	return s.trustsReviews(ctx, firstNonEmpty(todo.Origin, t.Origin, t.Supervisor), firstNonEmpty(todo.InboxItem, t.InboxItem), rolepipeline.Starting(ctx))
}

// trustsSessionTask is trustsReviews for the open to-do of Agent session on machine and, for a task leader's worker, for
// the leader's to-do too: a worker's own origin names only the leader's Agent. Without a known source it is not trusted.
func (s *Service) trustsSessionTask(ctx context.Context, machine, session string) bool {
	todo, ok := s.taskOf(ctx, machine, session)
	for _, a := range todo.Agents {
		if ok && a.Source == sourceWorker {
			lead, found := s.book().Now(a.Via)
			ok = found && lead.Origin != "" && s.trustsReviews(ctx, lead.Origin, lead.InboxItem, false)
		}
	}
	return ok && s.trustsReviews(ctx, todo.Origin, todo.InboxItem, false)
}
