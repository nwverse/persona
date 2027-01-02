package codexdaemon

import (
	"cmp"
	"context"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// coldResume explicitly loads and subscribes an idle history thread on this shared app-server after the caller
// verified no live writer or active writer lock holds it. Never called during session listing.
func (c *Remote) ColdResume(ctx context.Context, id string, src Source, cwd string) error {
	defer c.joins.Take(id)()
	c.mu.Lock()
	ready, wire := c.ready, c.wire
	existing, loaded := c.threads[src.thread]
	c.mu.Unlock()
	if !ready || wire == nil {
		return TakeoverRefusal("shared_unavailable")
	}
	if owner, _, err := c.pool.Owner(id); err == nil && owner != c {
		return TakeoverRefusal("writer_busy")
	} else if err != nil && !errors.Is(err, ErrNoOwner) {
		return err
	}
	if loaded && !existing.provisional && existing.joined {
		return nil
	}
	// Pre-register the subscription before thread/resume so immediate approval requests and turn events emitted
	// before the RPC returns are received instead of dropped, and concurrent refreshes cannot erase it.
	var readyCh chan struct{}
	c.mu.Lock()
	c.refreshSeq++
	preSeq := c.refreshSeq
	wasLoaded := false
	if cur, ok := c.threads[src.thread]; ok {
		wasLoaded = !cur.provisional
		cur.joined = true
		cur.pinnedSeq = preSeq
		cur.revision++
		if cur.files == nil {
			cur.files = map[string][]string{}
		}
		c.threads[src.thread] = cur
	} else {
		readyCh = make(chan struct{})
		c.threads[src.thread] = Thread{queueEpoch: new(byte),
			id:          src.thread,
			publicID:    id,
			cwd:         cwd,
			path:        src.path,
			status:      proto.StatusDone,
			joined:      true,
			provisional: true,
			ready:       readyCh,
			pinnedSeq:   preSeq,
			revision:    1,
			files:       map[string][]string{},
		}
	}
	preRev := c.threads[src.thread].revision
	c.mu.Unlock()

	var readyOnce sync.Once
	closeReady := func() {
		if readyCh != nil {
			readyOnce.Do(func() { close(readyCh) })
		}
	}

	rollback := func() {
		var cancelAsks []*remoteAsk
		c.mu.Lock()
		if cur, ok := c.threads[src.thread]; ok {
			if cur.provisional || !wasLoaded {
				c.queues.Forget(cur.publicID)
				delete(c.threads, src.thread)
			} else {
				cur.joined = false
				cur.ready = nil
				cur.revision++
				c.threads[src.thread] = cur
			}
		}
		for key, ask := range c.asks {
			if ask.thread == src.thread {
				delete(c.asks, key)
				cancelAsks = append(cancelAsks, ask)
			}
		}
		c.mu.Unlock()
		for _, ask := range cancelAsks {
			if c.pool.peer != nil {
				_ = c.pool.peer.Notify("interaction.dismiss", map[string]string{"id": ask.interaction})
			}
			ask.cancel()
		}
		closeReady()
	}

	var reply codex.ThreadReply[threadData]
	if err := wire.Call(ctx, "thread/resume", resumeParams{ThreadID: src.thread, ExcludeTurns: true}, &reply); err != nil {
		rollback()
		if WriterBusy(err) != nil {
			return TakeoverRefusal("writer_busy")
		}
		return err
	}
	if reply.Thread().ID != src.thread {
		rollback()
		return errors.New("app-server 接入返回了不同的会话")
	}
	d := reply.Thread()
	c.mu.Lock()
	c.refreshSeq++
	doneSeq := c.refreshSeq
	t := c.threads[src.thread]
	eventsArrived := t.revision != preRev
	t.id = src.thread
	t.publicID = id
	t.joined = true
	t.provisional = false
	t.ready = nil
	t.pinnedSeq = doneSeq
	if t.permissions.Revision() == existing.permissions.Revision() {
		reply.Observe(&t.permissions)
	}
	if title := cmp.Or(d.Name, d.Preview); title != "" {
		t.title = title
	}
	if threadCwd := localpath.StripWinExtendedPath(d.Cwd); threadCwd != "" {
		t.cwd = threadCwd
	} else if t.cwd == "" {
		t.cwd = localpath.StripWinExtendedPath(cwd)
	}
	t.path = cmp.Or(localpath.StripWinExtendedPath(d.Path), t.path, src.path)
	if m := cmp.Or(reply.Model(), d.Model); m != "" && (!eventsArrived || t.model == "") {
		t.model, t.effort = m, cmp.Or(reply.Effort(), d.Effort)
	}
	if tier := transcript.CodexServiceTier(reply.ServiceTier()); tier != "" && t.serviceTier == "" {
		t.serviceTier = tier
		t.serviceTierRevision++
	}
	if t.files == nil {
		t.files = map[string][]string{}
	}
	if !eventsArrived {
		t.status = d.Status.SessionStatus()
	}
	t.turn, t.interrupted = ResolveTurns(d.Turns, t.ended, d.Status.Type(), t.turn, true, t.interrupted)
	t.personaTurn, t.externalTurn = ResolveExternalTurn(t.status, t.turn, t.personaTurn, t.startingPersonaTurn, t.externalTurn)
	t.revision++
	c.threads[src.thread] = t
	c.mu.Unlock()
	c.pool.approvals.Forget(c, id)
	closeReady()
	c.checkPermissionSupport(ctx, t)
	c.pool.mu.Lock()
	if c.pool.config.Joined == nil {
		c.pool.config.Joined = map[string]string{}
	}
	c.pool.config.Joined[id] = c.spec.ID
	c.pool.mu.Unlock()
	c.pool.Remember()
	c.pool.Notify()
	return nil
}

func (c *Remote) Join(ctx context.Context, id string, remember bool) error {
	return c.joinWithMode(ctx, id, remember, remember, false)
}

func (c *Remote) joinWithMode(ctx context.Context, id string, explicit, remember, autoBackground bool) error {
	// Capture exit fence BEFORE waiting on the per-thread queue so a join that
	// began before grace expiry cannot write back config.Joined afterwards.
	exitedBeforeQueue, fence := c.pool.exits.JoinFence(id)
	if autoBackground && exitedBeforeQueue {
		return nil
	}
	if exitedBeforeQueue {
		remember = false
	}
	releaseJoin, err := c.joins.Enter(ctx, id)
	if err != nil {
		return err
	}
	defer releaseJoin()
	exitedAtHead, fenceAtHead := c.pool.exits.JoinFence(id)
	if autoBackground && exitedAtHead {
		return nil
	}
	if exitedAtHead || fenceAtHead != fence {
		remember = false
	}
	owner, t, err := c.pool.OwnerCtx(ctx, id)
	if err != nil || owner != c {
		if err != nil {
			var re *rpc.Error
			if errors.As(err, &re) {
				return re
			}
		}
		return codexdesktop.Refusal("codex_read_only", "无法确定原 app-server，未接入")
	}
	if t.parent != "" && explicit {
		return codexdesktop.Refusal("codex_read_only", "这个子 Agent 由父 Agent 驱动")
	}
	if t.joined {
		return nil
	}
	loadedSet, err := c.loadedCache.Get(ctx, c.ctx, explicit, DefaultLoadedCacheTTL, codexRefreshWait, c.loaded)
	if err != nil || !loadedSet[t.id] {
		return codexdesktop.Refusal("codex_read_only", "会话已不在原 app-server 中运行，未恢复或新建会话")
	}
	// Subscribe to the loaded thread with its existing runtime configuration.
	var reply codex.ThreadReply[threadData]
	c.mu.Lock()
	joining := c.threads[t.id]
	joining.joined = true
	joining.revision++
	c.threads[t.id] = joining
	c.mu.Unlock()
	if err = c.wire.Call(ctx, "thread/resume", resumeParams{ThreadID: t.id, ExcludeTurns: true}, &reply); err != nil {
		c.mu.Lock()
		joining = c.threads[t.id]
		joining.joined = false
		joining.revision++
		c.threads[t.id] = joining
		for key, ask := range c.asks {
			if ask.thread == t.id {
				delete(c.asks, key)
				ask.cancel()
			}
		}
		c.mu.Unlock()
		return err
	}
	if reply.Thread().ID != t.id {
		return errors.New("app-server 接入返回了不同的会话")
	}
	c.mu.Lock()
	current, ok := c.threads[t.id]
	if ok {
		current.joined = true
		if current.permissions.Revision() == t.permissions.Revision() {
			reply.Observe(&current.permissions)
		}
		if tier := transcript.CodexServiceTier(reply.ServiceTier()); tier != "" && current.serviceTier == "" {
			current.serviceTier = tier
			current.serviceTierRevision++
		}
		current.revision++
		if threadPath := localpath.StripWinExtendedPath(reply.Thread().Path); threadPath != "" {
			current.path = threadPath
		}
		if m := cmp.Or(reply.Model(), reply.Thread().Model); m != "" {
			current.model, current.effort = m, cmp.Or(reply.Effort(), reply.Thread().Effort)
		}
		current.turn, current.interrupted = ResolveTurns(reply.Thread().Turns, current.ended, reply.Thread().Status.Type(), current.turn, false, current.interrupted)
		c.threads[t.id] = current
	}
	c.mu.Unlock()
	if ok {
		c.pool.approvals.Forget(c, id)
		c.checkPermissionSupport(ctx, current)
	}
	if remember && ok {
		c.mu.Lock()
		stillJoined := c.ready && c.threads[t.id].joined
		c.mu.Unlock()
		remembered := false
		if stillJoined {
			c.pool.mu.Lock()
			if c.pool.remotes[c.spec.ID] == c && c.pool.exits.CanRememberJoin(id, fence) {
				if c.pool.config.Joined == nil {
					c.pool.config.Joined = map[string]string{}
				}
				c.pool.config.Joined[id] = c.spec.ID
				remembered = true
			}
			c.pool.mu.Unlock()
		}
		if remembered {
			c.pool.Remember()
		}
	}
	c.pool.Notify()
	return nil
}

func (n *Registry) Attach(ctx context.Context, id string) error {
	defer n.exec.Writes().Take(id)()
	c, _, err := n.OwnerCtx(ctx, id)
	if err != nil {
		return ownerRefusal(err, "仅查看")
	}
	exited := n != nil && n.exits.IsExited(id)
	if err := c.joinWithMode(ctx, id, true, !exited, false); err != nil {
		return err
	}
	if exited {
		n.exits.NoteTransientJoin(id)
	}
	return nil
}

func (c *Remote) HasThreadAsk(thread string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ask := range c.asks {
		if ask.thread == thread {
			return true
		}
	}
	return false
}

// forgetCodexJoin: Persona no longer joins Codex thread id again when its app-server comes back (config.Joined), once
// the conversation has moved on from it to Claude Code (sessionexec/switchflow/move.go). The join of the running connection stays
// until that connection ends: the list leaves the thread out meanwhile (parkedRow).
func (n *Registry) ForgetJoin(id string) {
	r := n
	if r == nil {
		return
	}
	r.mu.Lock()
	_, joined := r.config.Joined[id]
	delete(r.config.Joined, id)
	r.mu.Unlock()
	if joined {
		n.Remember()
	}
}

func TakeoverRefusal(key string) error {
	return codexdesktop.Refusal("codex_takeover_"+key, i18n.Err("codex-takeover."+key).Error())
}

type resumeParams struct {
	ExcludeTurns bool   `json:"excludeTurns"`
	ThreadID     string `json:"threadId"`
}
