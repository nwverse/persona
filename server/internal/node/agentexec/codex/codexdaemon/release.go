package codexdaemon

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Remote) enqueueBackgroundJoins(ids []string) {
	c.joinPool.Enqueue(c.ctx, ids, func(id string) {
		owner, t, err := c.pool.Owner(id)
		if err != nil || owner != c || t.joined || c.pool.exits.IsExited(id) || !c.pool.joins.Start(id, time.Now(), joinRetry) {
			return
		}
		jctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
		err = c.joinWithMode(jctx, id, false, false, true)
		cancel()
		c.pool.joins.End(id, err, time.Now(), joinRetry, joinRetryMax)
		if err != nil {
			if c.ctx.Err() == nil {
				c.pool.logf("codex %s: joining it on app-server %s failed, it stays on the terminal: %v", id, c.spec.ID, err)
			}
			return
		}
		c.pool.logf("codex %s: joined on app-server %s", id, c.spec.ID)
	})
}

func (c *Remote) reserveSend(raw string) func() {
	if c == nil {
		return func() {}
	}
	return c.release.ReserveWith(&c.mu, raw)
}

func (c *Remote) askFlagsLocked(thread string) (hasStale, hasPhone bool) {
	for _, ask := range c.asks {
		if ask.thread == thread {
			if ask.phoneTurn {
				hasPhone = true
			} else {
				hasStale = true
			}
		}
	}
	return hasStale, hasPhone
}

func (c *Remote) threadIdleLocked(t Thread) bool {
	_, hasPhoneAsk := c.askFlagsLocked(t.id)
	return c.release.ThreadIdle(t.id, t.status, t.turn, t.startingPersonaTurn, t.plan != nil && t.plan.phoneTurn, hasPhoneAsk)
}

func (c *Remote) threadIdle(t Thread) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadIdleLocked(t)
}

func (c *Remote) threadReleasableLocked(t Thread) bool {
	hasStale, hasPhoneAsk := c.askFlagsLocked(t.id)
	return c.release.ThreadReleasable(t.id, t.status, t.turn, t.personaTurn, t.startingPersonaTurn,
		hasStale, t.plan != nil && t.plan.phoneTurn, hasPhoneAsk)
}

func (c *Remote) threadReleasable(t Thread) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadReleasableLocked(t)
}

func (c *Remote) drainExitedAsksLocked(raw string, t *Thread) (cancelAsks []*remoteAsk, cleared bool) {
	if !c.release.CanDismissStaleAsks(raw, t.personaTurn, t.startingPersonaTurn) {
		return nil, false
	}
	// Never cancel a valid post-exit phone-turn plan or approval card.
	if t.plan != nil && !t.plan.phoneTurn {
		t.plan.stop()
		t.plan = nil
		cleared = true
	}
	for key, ask := range c.asks {
		if ask.thread == raw && !ask.phoneTurn {
			delete(c.asks, key)
			cancelAsks = append(cancelAsks, ask)
			cleared = true
		}
	}
	_, hasPhoneAsk := c.askFlagsLocked(raw)
	if t.status == proto.StatusBlocked && t.turn == "" && len(cancelAsks) > 0 && !hasPhoneAsk {
		t.status = proto.StatusIdle
	}
	if cleared {
		t.revision++
		c.threads[raw] = *t
	}
	return cancelAsks, cleared
}

func (c *Remote) notifyDismissedAsks(asks []*remoteAsk) {
	for _, ask := range asks {
		if c.pool.peer != nil {
			_ = c.pool.peer.Notify("interaction.dismiss", map[string]string{"id": ask.interaction})
		}
		ask.cancel()
	}
}

func (c *Remote) dismissExitedStaleInteractions(id string) {
	if c == nil || !c.pool.exits.IsExited(id) {
		return
	}
	src, ok := c.pool.Source(id)
	if !ok {
		return
	}
	c.mu.Lock()
	t, loaded := c.threads[src.thread]
	var cancelAsks []*remoteAsk
	var cleared, hasPhone bool
	if loaded {
		cancelAsks, cleared = c.drainExitedAsksLocked(src.thread, &t)
		_, hasPhoneAsk := c.askFlagsLocked(src.thread)
		hasPhone = hasPhoneAsk || (t.plan != nil && t.plan.phoneTurn) || !c.release.CanDismissStaleAsks(src.thread, t.personaTurn, t.startingPersonaTurn)
	}
	c.mu.Unlock()
	c.notifyDismissedAsks(cancelAsks)
	if loaded && cleared && !hasPhone {
		c.pool.approvals.Forget(c, id)
		c.pool.suggestions.DropNative(id)
		c.pool.Notify()
	}
}

func (c *Remote) enqueueBackgroundReleases(ids []string) {
	c.releasePool.Enqueue(c.ctx, ids, func(id string) {
		exits := c.pool.exits
		token, ok := exits.StartRelease(id, c.generation, exits.Now())
		if !ok {
			return
		}
		uctx, cancel := context.WithTimeout(c.ctx, exits.UnsubscribeTimeout())
		_, err := c.unsubscribeIdle(uctx, id, token)
		cancel()
		if err != nil && c.ctx.Err() == nil {
			c.pool.logf("codex %s: releasing exited thread on app-server %s failed: %v", id, c.spec.ID, err)
		}
	})
}

func (c *Remote) unsubscribeIdle(ctx context.Context, id string, token uint64) (bool, error) {
	exits := c.pool.exits
	releaseJoin, err := c.joins.Enter(ctx, id)
	if err != nil {
		exits.EndRelease(id, c.generation, token, err, exits.Now())
		return false, err
	}
	defer releaseJoin()
	settled := false
	settle := func(gen string, rerr error) {
		if !settled {
			settled = true
			exits.EndRelease(id, gen, token, rerr, exits.Now())
		}
	}
	defer settle("", nil)
	if !exits.IsExited(id) {
		return false, nil
	}
	src, ok := c.pool.Source(id)
	if !ok {
		return false, nil
	}
	c.mu.Lock()
	t, loaded := c.threads[src.thread]
	if !c.ready || c.wire == nil || !loaded {
		c.mu.Unlock()
		return false, nil
	}
	cancelAsks, _ := c.drainExitedAsksLocked(src.thread, &t)
	if !c.threadIdleLocked(t) {
		c.mu.Unlock()
		c.notifyDismissedAsks(cancelAsks)
		return false, nil
	}
	wire := c.wire
	c.mu.Unlock()
	c.notifyDismissedAsks(cancelAsks)
	c.pool.approvals.Forget(c, id)
	c.pool.suggestions.DropNative(id)
	if err := wire.Call(ctx, "thread/unsubscribe", map[string]string{"threadId": src.thread}, nil); err != nil {
		c.mu.Lock()
		if cur, exists := c.threads[src.thread]; exists {
			cur.joined = false
			cur.revision++
			c.threads[src.thread] = cur
		}
		c.mu.Unlock()
		settle(c.generation, err)
		return false, err
	}
	c.mu.Lock()
	if cur, exists := c.threads[src.thread]; exists {
		cur.joined = false
		cur.revision++
		c.threads[src.thread] = cur
		c.queues.Forget(id)
	}
	c.mu.Unlock()
	settle(c.generation, nil)
	c.pool.Notify()
	return true, nil
}
