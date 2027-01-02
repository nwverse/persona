package book

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// PlanCardReader reads the raw unclaimed plan cards. The implementation takes and releases the card/fleet locks; the
// approval lock is held across this read and the row scan.
type PlanCardReader interface {
	PendingPlanCards() []proto.Interaction
}

// PlanChanges publishes the single revision/change notification after the row lock is released but while A is held.
type PlanChanges interface {
	TodosChanged(context.Context)
}

// RefreshPlanApproval recomputes PlanPending for every live agent from the pending plan cards. With no card it clears
// stale truth. It holds the approval lock across the card read and the row scan, and notifies at most once when changed.
func (b *Book) RefreshPlanApproval(ctx context.Context, cards PlanCardReader, changes PlanChanges) {
	b.planApprovalMu.Lock()
	defer b.planApprovalMu.Unlock()

	planSessions := map[SessionRef]bool{}
	for _, ix := range cards.PendingPlanCards() {
		if ix.Kind == proto.IxPlan {
			planSessions[SessionRef{MachineID: ix.MachineID, SessionID: ix.SessionID}] = true
		}
	}

	b.mu.Lock()
	changed := false
	for _, t := range b.rows {
		pending := false
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil && planSessions[SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}] {
				pending = true
				break
			}
		}
		if t.PlanPending != pending {
			t.PlanPending, changed = pending, true
		}
	}
	b.mu.Unlock()

	if changed {
		changes.TodosChanged(ctx)
	}
}
