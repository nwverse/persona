package assistant

import (
	"context"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
)

func (s *Service) openTaskPlansForSession(ctx context.Context, session string) []time.Time {
	plans, _ := s.conversationPlans(ctx, session)
	out := make([]time.Time, 0, len(plans))
	for _, p := range plans {
		if s.planAwaitsOwnerStart(ctx, p) {
			out = append(out, p.CreatedAt)
		}
	}
	return out
}

func (s *Service) openPlanIDsForSession(ctx context.Context, _ string, session string) []string {
	plans, _ := s.conversationPlans(ctx, session)
	out := make([]string, 0, len(plans))
	for _, p := range plans {
		if p != nil && p.ID != "" && s.planAwaitsOwnerStart(ctx, p) {
			out = append(out, p.ID)
		}
	}
	return out
}

// planAwaitsOwnerStart reports whether a task plan is genuinely waiting for the owner to tap Start
// rather than already started, automatically released/admitting, worker-scoped, dismissed, or covered.
func (s *Service) planAwaitsOwnerStart(ctx context.Context, p *TaskPlan) bool {
	if p == nil || p.State != planOpen {
		return false
	}
	if len(p.Tasks) == 0 {
		return true
	}
	var active []PlanTask
	for _, task := range p.Tasks {
		if task.Skipped || task.CoveredBy != nil {
			continue
		}
		if task.TodoID != "" || task.OwnerStarted || task.automaticStartFailed || task.Parent != "" {
			return false
		}
		active = append(active, task)
	}
	if len(active) == 0 {
		return false
	}
	orchestrates := s.supervisionRoleOf(ctx, p.Conversation).IsLeader() || (s.isMain(ctx, p.Conversation) && !s.mainPlansWait)
	return gates.PlanAwaitsOwnerStart(orchestrates, s.selfPolicy(ctx, p.Conversation).ConfirmOutbound, len(active), func(i int) bool {
		t := active[i]
		return t.ConfirmOutbound == nil || *t.ConfirmOutbound || len(t.MemoryTopic) > 0 || t.RequestGate != "" || t.continuationNeedsOwner(true)
	}, func(i int) string { return active[i].OwnerStep })
}

// The owner's own kinds of step a planned task can declare (PlanTask.OwnerStep): what keeps a plan waiting for the
// owner's Start when its supervisor releases it. Kinds 4, 3 and 5 of the six the owner decides (card_layers.go).
const (
	ownerStepMoney        = "money"
	ownerStepOutward      = "outward"
	ownerStepIrreversible = "irreversible"
)

func validOwnerStep(step string) bool { return gates.ValidOwnerStep(step) }

func planOwnerStep(tasks []PlanTask) string {
	return gates.PickOwnerStep(len(tasks), func(i int) string { return tasks[i].OwnerStep })
}

func irreversibleScopeChanged(before, after, edit PlanTask) bool {
	sameCore := before.Title == after.Title && before.Prompt == after.Prompt && before.Machine == after.Machine &&
		before.Cwd == after.Cwd && before.MachinePolicy == after.MachinePolicy && before.Permission == after.Permission
	return gates.IrreversibleEditChanged(sameCore, reflect.DeepEqual(before.Workspace, after.Workspace), before.Goal, edit.Goal, before.DoneWhen, edit.DoneWhen, before.OutOfBounds, edit.OutOfBounds, before.BoundaryConstraints, edit.BoundaryConstraints)
}

func planCardSource(step string) string { return gates.PlanCardSource(step) }
