package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ownerApproved reports whether the owner started t themselves or granted its launch, on a card that named its mode.
func (t *PlanTask) ownerApproved() bool {
	return t.OwnerStarted || t.PermissionConfirmation != nil || t.ExecutionDecisionID != ""
}

// onlyReads reports whether t was asked to only read, in any of the three spellings (dispatchcap.ReadonlyIntent).
func (t *PlanTask) onlyReads() bool {
	return dispatchcap.ReadonlyIntent(t.Readonly, dispatchcap.AskedPermission(t.CallerPermission, t.Permission, t.preservePermission), t.Capability)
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

// trustsTaskReviews is trustsReviews for t's to-do, there or to be created. PlanOnly work stays untrusted.
func (s *Service) trustsTaskReviews(ctx context.Context, t *PlanTask) bool {
	todo, _ := s.book().Now(firstNonEmpty(t.TodoID, t.ReuseTodo))
	return !t.PlanOnly && s.trustsReviews(ctx, firstNonEmpty(todo.Origin, t.Origin, t.Supervisor), firstNonEmpty(todo.InboxItem, t.InboxItem), rolepipeline.Starting(ctx))
}

// planOnlyTodo reports whether todo, which is there, still waits in plan for the owner's Start (PlanOnly), or may: its plan
// is unreadable, or several name it.
func (s *Service) planOnlyTodo(ctx context.Context, todo todobook.Todo) bool {
	p, i, err := s.findPlanAssignment(ctx, todo, nil)
	return err != nil || p != nil && i >= 0 && p.Tasks[i].PlanOnly && !p.Tasks[i].ownerApproved()
}

// trustsPlan is trustsTaskReviews for t as conversation starts it. A to-do that is there keeps its plan's PlanOnly.
func (s *Service) trustsPlan(ctx context.Context, conversation string, t *PlanTask) bool {
	ctx = rolepipeline.WithStart(s.withVisitorOrigin(ctx, conversation))
	todo, ok := s.book().Now(firstNonEmpty(t.TodoID, t.ReuseTodo))
	return !(ok && s.planOnlyTodo(ctx, todo)) && s.trustsReviews(ctx, conversation, t.InboxItem, true) && s.trustsTaskReviews(ctx, t)
}

// needsOwnerToRead reports whether t reads for an untrusted source on an Agent, a stage's or its own, that may not start in plan.
func (s *Service) needsOwnerToRead(ctx context.Context, conversation string, t PlanTask) bool {
	p, err := s.previewRolePlan(ctx, t)
	return err == nil && !s.trustsPlan(ctx, conversation, &t) && !s.models().ReadersTakePlan(ctx, s.planTaskLaunchReq(ctx, &t), p, rolepipeline.OwnAgentReads(p, t.onlyReads(), t.ReuseTodo != ""), t.Machine == "" || t.canReroute())
}

// startsInPlan reports whether t, which conversation starts, begins with reading that only plan may hold back.
func (s *Service) startsInPlan(ctx context.Context, conversation string, t PlanTask) bool {
	p, err := s.previewRolePlan(ctx, t)
	return err == nil && rolepipeline.StartsReading(p, t.onlyReads()) && !t.ownerApproved() && !s.trustsPlan(ctx, conversation, &t)
}

// holdToPlan is rolepipeline.HoldToPlan for untrusted reading without the owner's approval. task is the one t starts with, nil later.
func (s *Service) holdToPlan(ctx context.Context, t todobook.Todo, task *PlanTask, r assistantwire.ResolvedLaunchWire, fit models.StartAgent, params map[string]any) error {
	reads := r.Capability == "readonly"
	if task != nil { // reviews on a to-do that was there before also start the plan's own Agent, which is not marked read-only
		reads = reads || task.PlanOnly
	} else if p, i, err := s.findPlanAssignment(ctx, t, nil); err == nil && p != nil && i >= 0 {
		task = &p.Tasks[i]
		reads = reads || task.PlanOnly && task.onlyReads()
	} else {
		task = &PlanTask{TodoID: t.ID, Origin: t.Origin, InboxItem: t.InboxItem, PlanOnly: err != nil}
	}
	if !reads || task.ownerApproved() || s.trustsTaskReviews(ctx, task) {
		return nil
	}
	return rolepipeline.HoldToPlan(fit, firstNonEmpty(r.LegacyLauncher, r.Runtime), params)
}

// trustsSessionTask is trustsReviews for the open to-do of Agent session on machine and, for a task leader's worker, for
// the leader's to-do too: a worker's own origin names only the leader's Agent. Without a known source, or while it is
// PlanOnly, a to-do is not trusted.
func (s *Service) trustsSessionTask(ctx context.Context, machine, session string) bool {
	trusts := func(t todobook.Todo) bool {
		return t.Origin != "" && !s.planOnlyTodo(ctx, t) && s.trustsReviews(ctx, t.Origin, t.InboxItem, false)
	}
	todo, ok := s.taskOf(ctx, machine, session)
	for _, a := range todo.Agents {
		if ok && a.Source == sourceWorker {
			lead, found := s.book().Now(a.Via)
			ok = found && trusts(lead)
		}
	}
	return ok && trusts(todo)
}
