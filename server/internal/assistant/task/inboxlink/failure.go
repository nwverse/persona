package inboxlink

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
)

// InboxEventRemover drops a retired external-event record.
type InboxEventRemover interface {
	RemoveInboxEvent(ctx context.Context, id string) (bool, error)
}

// UnhandledSignal maps an unhandled task Inbox event to the supervisor queue.
func UnhandledSignal(e turns.TaskInboxEvent) supervisequeue.Signal {
	in := e.Inbox
	in.ToAgent = "unhandled"
	return supervisequeue.Signal{
		Todo: e.Todo, Kind: supervisequeue.SigInbox, Key: e.ID,
		Machine: e.Machine, Session: e.Session,
		Detail: e.Failure + " Source event: " + e.Key, Inbox: &in,
	}
}

// RaiseEventFailure retires read-only PR activity or queues the blocking event for supervision.
func (b *Bridge) RaiseEventFailure(ctx context.Context, e turns.TaskInboxEvent) {
	t, ok := b.book.Now(e.Todo)
	if !ok {
		_, _ = b.host.QueueWake(ctx, WakeSupervisor(), UnhandledSignal(e))
		return
	}
	wait, _ := todobook.InboxForwardWait(t)
	if !b.links.FailedEventRetire(e.Inbox.Item, b.links.KindOf(e.Inbox.Item), e.Inbox.URL, e.Inbox.PRs,
		needsUserWake(t), func(u string) bool { return PRStatusUrgent(todobook.PrFacts(t, u)) }, wait) {
		_, _ = b.host.QueueWake(ctx, WakeSupervisor(), UnhandledSignal(e))
		return
	}
	if b.events != nil {
		if _, err := b.events.RemoveInboxEvent(ctx, e.ID); err != nil {
			b.host.Logf("task %s: retire read-only inbox event: %v", t.ID, err)
		}
	}
}
