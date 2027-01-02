package book

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/db"
)

// ErrExistingReviewSession refuses a reviewer that already works on the task.
var ErrExistingReviewSession = errors.New("review requires a new independent session")

// ReviewSlotWrite is one change to the review slots of a task. Its rule reads the row and ledger as they are when it is
// written, so a slot that moved on in the meantime refuses it.
type ReviewSlotWrite struct {
	rule func(Todo, *Supervision) (bool, error)
}

// Apply makes the change on v, the ledger of row t. False leaves v as it was, with the reason when there is one to tell.
func (w ReviewSlotWrite) Apply(t Todo, v *Supervision) (bool, error) {
	if w.rule == nil {
		return false, nil
	}
	return w.rule(t, v)
}

// onRunningSlot is a change to slot id of an open task while it runs.
func onRunningSlot(id string, change func(*ManualReviewSlot) bool) ReviewSlotWrite {
	return ReviewSlotWrite{rule: func(t Todo, v *Supervision) (bool, error) {
		slot := v.RunningReview(id)
		return t.DoneAt == nil && slot != nil && change(slot), nil
	}}
}

// ReviewSlotRefusal says why t takes no new review now; nil when it does.
func ReviewSlotRefusal(t Todo) error {
	if t.DoneAt != nil || t.Cancelled() {
		return db.ErrTodoCompleted
	}
	return t.Supervision.CanReview()
}

// ReserveReviewSlot opens slot id on an open supervised task with no running review and rounds left.
func ReserveReviewSlot(id string, at time.Time) ReviewSlotWrite {
	return ReviewSlotWrite{rule: func(t Todo, v *Supervision) (bool, error) {
		if err := ReviewSlotRefusal(t); err != nil {
			return false, err
		}
		v.ReviewSlots = append(v.ReviewSlots, ManualReviewSlot{ID: id, State: "running", StartedAt: at})
		return true, nil
	}}
}

// BindReviewSlot names the reviewer of a reserved slot. A session already on the task is refused.
func BindReviewSlot(id, machine, session string) ReviewSlotWrite {
	bind := onRunningSlot(id, func(slot *ManualReviewSlot) bool {
		if slot.SessionID != "" {
			return false
		}
		slot.MachineID, slot.SessionID = machine, session
		return true
	})
	return ReviewSlotWrite{rule: func(t Todo, v *Supervision) (bool, error) {
		if slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.SessionID == session }) {
			return false, ErrExistingReviewSession
		}
		return bind.rule(t, v)
	}}
}

// ReportReviewSlot keeps the latest words of the slot's reviewer. done ends the slot with the verdict they open with.
func ReportReviewSlot(id, machine, session, report string, done bool, at time.Time) ReviewSlotWrite {
	return onRunningSlot(id, func(slot *ManualReviewSlot) bool {
		if session == "" || slot.MachineID != machine || slot.SessionID != session {
			return false
		}
		if done {
			slot.Finish(report, at)
		} else {
			slot.Report = report
		}
		return true
	})
}

// FailReviewSlot ends a running slot without a verdict.
func FailReviewSlot(id, report string, at time.Time) ReviewSlotWrite {
	return onRunningSlot(id, func(slot *ManualReviewSlot) bool {
		slot.State, slot.EndedAt, slot.Report = "failed", at, report
		return true
	})
}

// MarkReviewSlotOffline moves the offline mark of a running slot from seen to since (zero: back online).
func MarkReviewSlotOffline(id string, seen, since time.Time) ReviewSlotWrite {
	return onRunningSlot(id, func(slot *ManualReviewSlot) bool {
		if slot.OfflineSince != seen {
			return false
		}
		slot.OfflineSince = since
		return true
	})
}

// WriteReviewSlot commits one change to the review slots of task id.
func (b *Book) WriteReviewSlot(ctx context.Context, id string, w ReviewSlotWrite, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	if w.rule == nil {
		return LedgerResult{}, false, nil
	}
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	defer tx.abort() // a rule that panics must not keep the writers
	changed, refused := w.Apply(tx.t, tx.v)
	if !changed {
		return LedgerResult{}, false, refused
	}
	return tx.commitResult()
}
