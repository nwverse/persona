package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

type queueRevisionKey struct{}

func displayedRevision(ctx context.Context) string {
	revision, _ := ctx.Value(queueRevisionKey{}).(string)
	return revision
}

// codexTerminalQueueDispatch is whether a message sent to the terminal of a Codex goes to its app-server instead: the
// one that runs the thread there has a turn under way.
func (n *Node) codexTerminalQueueDispatch(ctx context.Context, id string) (bool, error) {
	route, routed := sessionexec.RouteFrom(ctx)
	if !routed || route.Kind != proto.SessionRouteTerminal {
		return false, nil
	}
	if _, err := n.PaneForRoute(id, route); err != nil {
		return false, err
	}
	c, t, err := n.codexPool.Owner(id)
	return err == nil && c.Connected() && t.ID() != "" &&
		(t.Status() == proto.StatusWorking || t.Status() == proto.StatusBlocked || t.Turn() != ""), nil
}

// sendCodexQueuedNow delivers the first queued follow-up now. While a turn runs it joins that turn (#21867). After an
// interrupted turn, which stops Codex from draining its queue, it starts the next one (#34268). After a turn that ended
// by itself it is refused: Codex is about to run it.
func (n *Node) sendCodexQueuedNow(ctx context.Context, id string) error {
	unlock, err := n.execution().InputTurn(ctx, id, &n.sessionLaunch, n.books().Switches())
	if err != nil {
		return err
	}
	defer unlock()
	c, t, err := n.codexPool.OwnerCtx(ctx, id)
	if runtimeextras.RPCCode(err) == sessionexec.CodeRouteUnavailable {
		return err
	}
	if err != nil || !c.Connected() || t.ID() == "" {
		return sessionexec.Refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	want := displayedRevision(ctx)
	queue := codexqueue.NewThread(c.Call, t.ID())
	// Only a mark of the entry's own says that it ran: the line its echo matched may be the same words typed elsewhere.
	consumed := func(e codexqueue.Entry) bool {
		rec, _ := n.echoes.Record(id, e.ClientMsgID())
		return n.codexWithdrawals.Delivered(t.PublicID(), e) || e.ClientMsgID() != "" && !rec.Consumed.IsZero()
	}
	takeConsumed := func(e codexqueue.Entry) {
		n.codexWithdrawals.NoteDelivered(t.PublicID(), e)
		n.markCodexQueuedConsumed(id, e.ClientMsgID())
	}
	var left []codexqueue.Entry
	switch turn, interrupted := c.SendNowTurn(ctx, t); {
	case turn != "":
		left, err = queue.Steer(ctx, want, turn, consumed, takeConsumed)
	case interrupted:
		left, err = queue.Start(ctx, want, consumed, func(e codexqueue.Entry, turn string) {
			takeConsumed(e)
			c.QueueStarted(t, turn)
		})
	default:
		err = sessionexec.Refusal("send_now_unsupported", "The Codex turn just ended, so Send now cannot steer into it without starting a new turn.", nil)
	}
	if err != nil {
		if runtimeextras.RPCCode(err) == "send_now_unrecognized" || runtimeextras.RPCCode(err) == "nothing_queued" {
			c.RefreshQueue(t)
		}
		return err
	}
	texts, _, hidden := codexqueue.ProjectSnapshot(left)
	c.RememberQueue(t.PublicID(), t, texts, codexqueue.Revision(t.ID(), left), hidden)
	n.codexPool.Notify()
	n.notifySessionsSoon()
	return nil
}

// editCodexQueue takes one entry off the queue: a deletion, or the start of an edit, which puts the entry back in the
// composer at its place in the queue this answers with.
func (n *Node) editCodexQueue(ctx context.Context, id string, keep []int, shown []string) ([]string, error) {
	edit, err := codexqueue.PlanEdit(keep, shown)
	if err != nil {
		return nil, err
	}
	unlock, err := n.execution().InputTurn(ctx, id, &n.sessionLaunch, n.books().Switches())
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, t, err := n.codexPool.OwnerCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	if !c.Connected() || t.ID() == "" || t.Parent() != "" {
		return nil, sessionexec.Refusal("queue_edit_unsupported", "This Codex conversation has no writable app-server queue.", nil)
	}
	queue := codexqueue.NewThread(c.Call, t.ID())
	entry, err := edit.Find(ctx, queue)
	if err != nil {
		return nil, err
	}
	if err = queue.Delete(ctx, entry); err == nil {
		left := edit.Remaining()
		texts, _, hidden := codexqueue.ProjectSnapshot(left)
		c.RememberQueue(id, t, texts, codexqueue.Revision(t.ID(), left), hidden)
		n.markCodexQueuedWithdrawn(id, entry.ClientMsgID(), nil)
	}
	c.RefreshQueue(t)
	if err != nil {
		return nil, err
	}
	n.codexPool.Notify()
	n.notifySessionsSoon()
	return shown, nil
}

func (n *Node) ObserveWire(session, home, thread string, ids []string) {
	n.Observe(session, home, thread, ids, codexqueue.SourceWire, true)
}
func (n *Node) WireQueued(session, home, thread, client string) {
	n.noteCodexQueued(session, home, thread, client, codexqueue.SourceWire)
}
func (n *Node) WireQueue(ctx context.Context, session, thread string, call func(context.Context, string, any, any) error) ([]string, []string, string, int, error) {
	queue := codexqueue.NewThread(call, thread)
	if session == "" {
		texts, ids, revision, err := queue.Snapshot(ctx)
		return texts, ids, revision, 0, err
	}
	return n.codexWithdrawals.Snapshot(ctx, session, queue)
}
