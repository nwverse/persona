package codexdaemon

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Live rows request renewal before this freshness window closes (#21867).
const QueueCacheTTL = 30 * time.Second

// Registration and inventory removal share c.mu. A late connection can
// only touch its own cache. Refresh callbacks never take the owner lock.
func (c *Remote) refreshQueueLocked(t Thread) {
	if !c.ready || c.wire == nil || t.id == "" || t.archived || t.queueClosed {
		return
	}
	c.queues.RefreshRevisionInternal(t.publicID, c, func(cur *Remote, _ string) ([]string, []string, string, int, error) {
		return cur.pool.delivery.WireQueue(cur.ctx, t.publicID, t.id, cur.wire.Call)
	}, func(cur *Remote, ids []string, ok bool) { cur.queueChanged(t, ids, ok) })
}

func (c *Remote) queueChanged(t Thread, ids []string, ok bool) {
	if ok {
		c.pool.delivery.ObserveWire(t.publicID, c.spec.Home, t.id, ids)
	}
	c.pool.updates.Soon()
}

func (c *Remote) ProjectQueue(s *proto.Session, source Thread) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[source.id]
	if !ok || t.queueEpoch != source.queueEpoch || s.Capabilities == nil || !c.ready || c.wire == nil || t.archived || t.queueClosed || t.publicID != s.SessionID {
		return
	}
	// Discovery alone does not make an idle history row an active owner.
	// A live or resumed top-level thread can inherit a quiet queue.
	if t.parent == "" && t.created.IsZero() && len(s.Queued) == 0 &&
		(t.joined || t.interrupted || t.turn != "" || t.status == proto.StatusWorking || t.status == proto.StatusBlocked) {
		c.queues.BeginThread(t.publicID, true)
	}
	// A native row without Send now needs no wire lookup to be displayed.
	// A clickable row needs a persistent revision before it can be acted on.
	sendNow := s.Capabilities.QueueSendNow
	verify := (len(s.Queued) > 0 || s.QueuedInternal() > 0) && sendNow != nil && *sendNow
	texts, revision, internal, unknown := c.queues.ProjectInternal(t.publicID, QueueCacheTTL, verify, func() ([]string, []string, string, int, error) {
		return c.pool.delivery.WireQueue(c.ctx, t.publicID, t.id, c.wire.Call)
	}, func(ids []string, ok bool) { c.queueChanged(t, ids, ok) })
	if texts != nil || unknown {
		s.SetQueue(texts, internal)
		caps := *s.Capabilities
		caps.QueueRevision, caps.QueueUnverified = revision, unknown
		s.Capabilities = &caps
	}
}

// sendNowTurn is the turn of t a queued message can join now, "" when none runs; interrupted is then whether the thread's
// queue waits because its last turn was stopped.
func (c *Remote) SendNowTurn(ctx context.Context, t Thread) (turn string, interrupted bool) {
	c.mu.Lock()
	if live, ok := c.threads[t.id]; ok {
		t = live
	}
	c.mu.Unlock()
	if t.turn != "" && t.turn != t.ended && (t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.status == "") {
		return t.turn, false
	}
	id, paused, ok := c.turnState(ctx, t.id)
	switch {
	case !ok:
		return "", t.interrupted
	case id != "" && id != t.ended:
		return id, false
	}
	return "", paused
}

// queueStarted notes the turn a queued message started, before Codex reports it.
func (c *Remote) QueueStarted(owner Thread, turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[owner.id]
	if !ok || t.queueEpoch != owner.queueEpoch || t.queueClosed || t.archived {
		return
	}
	t.interrupted, t.externalTurn, t.status = false, false, proto.StatusWorking
	if turn != "" {
		t.turn, t.personaTurn = turn, turn
	}
	t.revision++
	c.threads[t.id] = t
}

func (c *Remote) RefreshQueue(t Thread) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.threads[t.id]; ok && cur.queueEpoch == t.queueEpoch {
		c.refreshQueueLocked(cur)
	}
}

func (c *Remote) RememberQueue(id string, t Thread, texts []string, revision string, internal int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.threads[t.id]; ok && cur.queueEpoch == t.queueEpoch && !cur.queueClosed && !cur.archived {
		c.queues.RememberRevision(id, texts, revision, time.Now(), internal)
	}
}

type Delivery interface {
	ObserveWire(session, home, thread string, ids []string)
	WireQueued(session, home, thread, client string)
	WireQueue(context.Context, string, string, func(context.Context, string, any, any) error) ([]string, []string, string, int, error)
}
