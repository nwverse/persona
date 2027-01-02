package book

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/db"
)

// ConversationHistory is every task opened from conversation ("*": any).
func (b *Book) ConversationHistory(ctx context.Context, conversation string) []Todo {
	return b.listForConversation(ctx, conversation, nil)
}

// ConversationOpen is the open tasks opened from conversation.
func (b *Book) ConversationOpen(ctx context.Context, conversation string) []Todo {
	return b.listForConversation(ctx, conversation, func(t *Todo) bool {
		return t.Origin == conversation && t.DoneAt == nil
	})
}

// ConversationOutcomes is the tasks closed since with (failed=true) or without a failed start.
func (b *Book) ConversationOutcomes(ctx context.Context, conversation string, since time.Time, failed bool) []Todo {
	return b.listForConversation(ctx, conversation, func(t *Todo) bool {
		if failed {
			return t.DoneAt != nil && t.StartError != "" && !t.DoneAt.Before(since)
		}
		return t.DoneAt != nil && t.StartError == "" && !t.DoneAt.Before(since)
	})
}

// OpenTracked is the live-work wildcard set of tasks that are not done.
func (b *Book) OpenTracked(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil })
}

// ActiveTracked is the open, non-cancelled tracked tasks other than exceptID (empty excludes none).
func (b *Book) ActiveTracked(ctx context.Context, exceptID string) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.ID != exceptID && t.DoneAt == nil && !t.Cancelled()
	})
}

// OpenSupervised is the open tasks carrying supervision.
func (b *Book) OpenSupervised(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.DoneAt == nil && t.Supervision != nil
	})
}

// PendingRechecks is the open tasks with a pending delivery recheck.
func (b *Book) PendingRechecks(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.DoneAt == nil && PendingDeliveryRecheck(t.Supervision) != nil
	})
}

// MachineFacts supplies the manager's canonical machine identity to a recovery sweep.
type MachineFacts interface {
	Canonical(machine string) string
}

// RecoverableOn is the supervised tasks whose unreleased agent is on machine, plus open supervised tasks the
// sweep must reconsider. Canonicalization of agent machine IDs goes through facts.
func (b *Book) RecoverableOn(ctx context.Context, machine string, facts MachineFacts) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		if t.Supervision == nil || len(t.Agents) == 0 {
			return false
		}
		if t.DoneAt != nil {
			for _, a := range t.Agents {
				if a.ReleasedAt == nil && a.DismissedAt == nil && facts.Canonical(a.MachineID) == machine {
					return true
				}
			}
			return false
		}
		switch t.Supervision.StateOf(*t) {
		case ReviewClosing, ReviewTimedOut, ReviewUserCheck, ReviewPending:
			return false
		}
		return true
	})
}

// MainTransfer is the open tasks whose origin or supervisor is the replaced main conversation from.
func (b *Book) MainTransfer(ctx context.Context, from string) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return taskOpenSup2(*t) && (t.Origin == from || t.Supervision != nil && t.Supervision.Supervisor == from)
	})
}

// SupervisorTransfer is the tasks not closed for good supervised by supervisor.
func (b *Book) SupervisorTransfer(ctx context.Context, supervisor string) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return !t.ClosedForGood() && t.Supervision != nil && t.Supervision.Supervisor == supervisor
	})
}

// UnclosedSupervised is the supervised tasks not closed for good.
func (b *Book) UnclosedSupervised(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && !t.ClosedForGood()
	})
}

// WatchableWork is the supervised tasks still open or whose start failed.
func (b *Book) WatchableWork(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && (t.DoneAt == nil || t.FailedStart())
	})
}

// WaitingStarts is the tasks whose start is still waiting at before.
func (b *Book) WaitingStarts(ctx context.Context, before time.Time) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool { return TodoWaitsForStart(*t, before) })
}

// OwnerOnlyWaits is the tasks whose owner-only wait came from the done judge.
func (b *Book) OwnerOnlyWaits(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool { return judgeOwnerWaitOnly(*t) })
}

// PendingHandoffs is the open parked tasks with a handoff for the given machine, session and optional client message.
func (b *Book) PendingHandoffs(ctx context.Context, machine, session, clientMsgID string) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		if t.DoneAt != nil || t.Supervision == nil {
			return false
		}
		p := t.Supervision.Parking()
		return p != nil && p.Handoff != nil && p.Handoff.Machine == machine && p.Handoff.Session == session &&
			(clientMsgID == "" || p.Handoff.ID == clientMsgID)
	})
}

// ReviewRuns is the tasks carrying an automatic review run or a running review slot.
func (b *Book) ReviewRuns(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && (t.Supervision.AutoReview != nil || t.Supervision.HasRunningReview())
	})
}

// RunningCodeReviews is the automatic review runs still running with a session.
func (b *Book) RunningCodeReviews(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && t.Supervision.AutoReview != nil &&
			t.Supervision.AutoReview.State == AutoRunning && t.Supervision.AutoReview.SessionID != ""
	})
}

// OtherOpen is the open tasks other than exceptID.
func (b *Book) OtherOpen(ctx context.Context, exceptID string) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.ID != exceptID && t.DoneAt == nil
	})
}

// ParkedTasks is the open tasks with a current park.
func (b *Book) ParkedTasks(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		return t.DoneAt == nil && t.Supervision.Parking() != nil
	})
}

// ParkReplyTasks is the parked person-reply tasks waiting on someone else with a bound reply.
func (b *Book) ParkReplyTasks(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		p := t.Supervision.Parking()
		return t.DoneAt == nil && p != nil && p.WaitingOn == ParkSomeoneElse && !p.At.IsZero() &&
			ParkReplyBinding(p.Evidence)
	})
}

// ParkWakeTasks is the parked person-reply tasks whose wake has not fired.
func (b *Book) ParkWakeTasks(ctx context.Context) []Todo {
	return b.listForConversation(ctx, "*", func(t *Todo) bool {
		p := t.Supervision.Parking()
		return t.DoneAt == nil && p != nil && p.WaitingOn == ParkSomeoneElse && !p.At.IsZero() &&
			p.Evidence != nil && p.Evidence.WakeOn != nil && p.Evidence.WakeOn.Woke == nil
	})
}

// TodoWaitsForStart reports whether the task's start is waiting since.
func TodoWaitsForStart(t Todo, since time.Time) bool {
	return startfailure.TodoWaitsForStart(t.Origin, t.StartError, t.DoneAt != nil, t.Cancelled(),
		db.TodoPutOff(t.SomedayUntil), TodoHasActiveAgent(t), t.ReopenedAt, since)
}
