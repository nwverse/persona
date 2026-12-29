package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// The private app-server shares the projection cache with the session list.
func (n *Node) rememberAssistantCodexQueue(ctx context.Context, c *codexConn, thread string) {
	if c != nil && thread != "" {
		nodeassistant.RememberCodexQueue(ctx, &n.codexQueues, &c.queueRecovery, nodeassistant.QueueCall(c.call), thread)
	}
}

func (n *Node) refreshAssistantCodexQueue(c *codexConn, thread string) {
	if c == nil || thread == "" {
		return
	}
	nodeassistant.RefreshCodexQueue(&n.codexQueues, &codexRemote{wire: c}, thread, func(r *codexRemote) (*nodeassistant.QueueRecovery, nodeassistant.CodexQueueCallFunc) {
		return &r.wire.queueRecovery, nodeassistant.QueueCall(r.wire.call)
	}, func() { n.notifySessionsSoon() })
}

func (n *Node) assistantCodexSendNow(ctx context.Context, p *assistantProc) (bool, error) {
	c := p.cx
	if c == nil {
		return false, refusal("queue_unsupported", "No live Codex connection.", nil)
	}
	defer c.queueRecovery.Begin()()
	d := w123SendNowDeps{n, c, p}
	thread, _, _ := d.ThreadSnapshot()
	pending, _, _ := d.SendNowDoubt(thread)
	if err := nodeassistant.CodexSendNow(ctx, nodeassistant.QueueCall(c.call), d); err != nil {
		return false, err
	}
	n.notifySessions()
	return pending == "", nil
}

type w123SendNowDeps struct {
	n *Node
	c *codexConn
	p *assistantProc
}

func (d w123SendNowDeps) ThreadSnapshot() (thread, turnID, endedTurn string) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	return d.c.threadID, d.c.turnID, d.c.endedTurnID
}

func (d w123SendNowDeps) TurnStarted(id string) {
	d.c.mu.Lock()
	d.c.turnID = id
	d.c.endedTurnID = ""
	d.c.mu.Unlock()
	d.p.mu.Lock()
	d.p.busy = true
	d.p.turnInterrupted = false
	d.p.lastActive = time.Now()
	d.p.mu.Unlock()
}

func (d w123SendNowDeps) CachedWant(thread string) ([]string, string, bool) {
	return d.n.codexQueues.CachedRevision(thread, time.Now(), codexQueueCacheTTL)
}

func (d w123SendNowDeps) RememberTexts(thread string, texts []string, revision string) {
	d.n.codexQueues.RememberRevision(thread, texts, revision, time.Now())
}

func (d w123SendNowDeps) RememberQueue(ctx context.Context, thread string) {
	d.n.rememberAssistantCodexQueue(ctx, d.c, thread)
}

func (d w123SendNowDeps) EditState(thread string) (string, *nodeassistant.QueueRecovery) {
	pending, _, _ := d.SendNowDoubt(thread)
	return pending, &d.c.queueRecovery
}

func (d w123SendNowDeps) FinishEdit(ctx context.Context, thread string, failed bool, move *nodeassistant.QueueMove) {
	if failed {
		d.c.queueRecovery.Track(move)
		d.n.refreshAssistantCodexQueue(d.c, thread)
		return
	}
	d.RememberQueue(ctx, thread)
	d.n.notifySessions()
}

func (d w123SendNowDeps) SendNowDoubt(thread string) (submissionID, clientMsgID string, steerUnknown bool) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	if doubt := d.c.sendNowDoubt; doubt != nil && d.c.threadID == thread {
		return doubt.submissionID, doubt.clientMsgID, doubt.steerUnknown
	}
	return "", "", false
}

func (d w123SendNowDeps) SetSendNowDoubt(thread, submissionID, clientMsgID string, steerUnknown bool) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	if d.c.threadID != thread {
		return
	}
	d.c.sendNowDoubt = nil
	if submissionID != "" {
		d.c.sendNowDoubt = &codexSendNowDoubt{steerUnknown: steerUnknown, submissionID: submissionID, clientMsgID: clientMsgID}
	}
}

func (n *Node) assistantCodexEditQueue(ctx context.Context, p *assistantProc, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	c := p.cx
	if c == nil {
		return proto.QueueEdit{}, refusal("queue_unsupported", "this conversation's agent takes messages as they come: nothing waits", nil)
	}
	defer c.queueRecovery.Begin()()
	d := w123SendNowDeps{n, c, p}
	thread, _, _ := d.ThreadSnapshot()
	if thread == "" {
		return proto.QueueEdit{}, refusal("nothing_queued", "No Codex thread.", nil)
	}
	return nodeassistant.CodexEditQueue(ctx, nodeassistant.QueueCall(c.call), d, thread, keep, expected, revision)
}
