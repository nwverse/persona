package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

// resolveSendReplyWake is the root's fact gathering for an omitted reply_wake;
// the decision itself lives in agentwait.ResolveDefaultReplyWake.
func (s *Service) resolveSendReplyWake(ctx context.Context, self, machine, session string, omitted, handoff bool, target proto.Session) (agentwait.ReplyWakePolicy, bool) {
	cfg := s.settings(ctx)
	facts := agentwait.NewDefaultReplyWakeFacts(
		omitted, handoff, false, cfg.ReplyWake.Saved(), s.supervisionMode(ctx), false, target.Loop != nil)
	if t, ok := s.taskOf(ctx, machine, session); ok {
		facts = facts.WithSupervisedTask(s.effectiveSupervisor(ctx, cfg, t) == self, t.Supervision.Parking() != nil)
	}
	return agentwait.ResolveDefaultReplyWake(facts)
}

func replyNotices(list []supervisequeue.Signal) []agentwait.ReplyNotice {
	var out []agentwait.ReplyNotice
	for _, g := range list {
		if g.Kind == supervisequeue.SigAgentSendReplies {
			out = append(out, g.ReplyNotice())
		}
	}
	return out
}

func replySignal(n agentwait.ReplyNotice) supervisequeue.Signal {
	g := supervisequeue.Signal{Kind: supervisequeue.SigAgentSendReplies}
	g.To, g.Todo, g.Key, g.AgentSendReplyWake = n.Address()
	g.At, g.NotBefore, g.AgentSendReplyWakeInterval = n.Timing()
	g.Detail, g.AgentSendIncomplete, g.AgentSendTargets, g.AgentSendTracked = n.Summary()
	return g
}

func (s *Service) applyReplyWakes(retracts, wakes []agentwait.ReplyNotice) {
	for _, g := range retracts {
		s.retractSuperviseSignal(replySignal(g))
	}
	for _, g := range wakes {
		s.signal(replySignal(g))
	}
}

func (s *Service) trackAgentSendReplyWait(ctx context.Context, self, machine string, pre proto.Session, sentAt time.Time, policy agentwait.ReplyWakePolicy, inputID string) {
	var todoID string
	if t, ok := s.taskOf(ctx, machine, pre.SessionID); ok {
		owner := t.Origin
		if t.Supervision != nil {
			owner = s.effectiveSupervisor(ctx, s.settings(ctx), t)
		}
		if owner == self {
			todoID = t.ID
		}
	}

	var restored *agentwait.ReplyNotice
	if policy.Mode() != agentwait.ReplyWakeImmediate {
		s.restoreSupervisePending(context.Background())
		b := &s.supervise
		b.mu.Lock()
		g, ok := b.pending[agentwait.ReplyWakeID(todoID, self)]
		if ok {
			pending := g.ReplyNotice()
			restored = &pending
		}
		b.mu.Unlock()
	}
	s.applyReplyWakes(s.tasks.replyWaits.Track(self, todoID, machine, pre, sentAt, policy, inputID, agentLabel(pre), restored))
}

// mergeReplyPolicies is next with the replies cur still had to tell of, whose batch is retired then.
func (s *Service) mergeReplyPolicies(cur, next supervisequeue.Signal) supervisequeue.Signal {
	merged, both := next.MergeReplyPolicy(cur)
	if both {
		s.tasks.replyWaits.RetireMerged(cur.ReplyNotice(), merged.ReplyNotice())
	}
	return merged
}

func (s *Service) reconcileAgentSendReplyWaits(machine string, list []proto.Session, now time.Time) {
	wakes, traces := s.tasks.replyWaits.Reconcile(machine, list, now)
	agentwait.LogReplyWakeTraces(s.logf, traces)
	s.applyReplyWakes(nil, wakes)
}

// sweepAgentSendReplyWaits reuses cached rows: the node sends no new event for an unchanged inventory, even after
// an offline target has passed its grace period or a fast turn has ended before its send registered.
func (s *Service) sweepAgentSendReplyWaits(now time.Time) {
	if s.devs == nil {
		return
	}

	for _, machine := range s.tasks.replyWaits.PendingMachines() {
		if !s.devs.ConnectedAt(machine).IsZero() {
			if list, ok := s.devs.Sessions(machine); ok {
				s.reconcileAgentSendReplyWaits(machine, list, now)
			}
		}
	}
}

// noteAgentSendReplyRead consumes settled or already-completed waits for ref when the sending
// conversation reads it back with agent_read, while leaving mid-turn peeks waiting.
func (s *Service) noteAgentSendReplyRead(self, machine string, sess proto.Session, items []proto.Item, readAt time.Time) {
	if self == "" || machine == "" || sess.SessionID == "" {
		return
	}
	ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}

	s.applyReplyWakes(s.tasks.replyWaits.Read(self, ref, sess, items, readAt))
	s.consumePendingAgentSendReplyTarget(self, ref, readAt, false)
}

// dismissAgentSendReplyTarget retires any tracked wait or pending wake for (self, ref) after an
// explicit handling action (non-tracked agent_send, agent_interrupt, agent_archive).
func (s *Service) dismissAgentSendReplyTarget(self string, ref SessionRef, at time.Time) {
	if self == "" || ref.MachineID == "" || ref.SessionID == "" {
		return
	}

	s.applyReplyWakes(s.tasks.replyWaits.DismissTarget(self, ref, at))
	s.consumePendingAgentSendReplyTarget(self, ref, at, false)
}

// dismissAgentSendReplyWaitsForTodo retires reply waits and pending supervisequeue.SigAgentSendReplies wakes for
// todoID. When self is empty (closed/deleted to-do), every supervisor's waits on todoID are retired.
func (s *Service) dismissAgentSendReplyWaitsForTodo(self, todoID string, at time.Time, agents ...todobook.TodoAgent) {
	if todoID == "" {
		return
	}

	var refs []SessionRef
	for _, a := range agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			refs = append(refs, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
		}
	}
	s.applyReplyWakes(s.tasks.replyWaits.DismissTodo(self, todoID, at, refs))
	s.retractPendingAgentSendRepliesForTodo(self, todoID, at)
}

// noteAgentSendInteractionAnswered retracts a pending needs_you wake for (self, machine, sessionID)
// and resets an active tracked target to wait for the post-answer reply.
func (s *Service) noteAgentSendInteractionAnswered(self, machine, sessionID string, sess proto.Session, at time.Time) {
	if self == "" || machine == "" || sessionID == "" {
		return
	}
	ref := SessionRef{MachineID: machine, SessionID: sessionID}

	retracts, activeInBatch := s.tasks.replyWaits.Answer(self, ref, sess, at)
	s.applyReplyWakes(retracts, nil)
	if !activeInBatch {
		s.consumePendingAgentSendReplyTarget(self, ref, at, true)
	}
}

func clearEmptyBatchBucketLocked(b *superviseBook, to string) {
	if to == "" {
		return
	}
	for _, other := range b.pending {
		if other.BatchTo == to {
			return
		}
	}
	delete(b.batch, to)
}

// consumePendingAgentSendReplyTarget narrows or retracts restored pending/durable supervisequeue.SigAgentSendReplies
// entries for self when ref is read or handled after a restart (when the target has no live batch).
func (s *Service) consumePendingAgentSendReplyTarget(self string, ref SessionRef, at time.Time, onlyNeedsYou bool) {
	b := &s.supervise
	w := &s.tasks.replyWaits
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()

	narrow := func(cur supervisequeue.Signal) (supervisequeue.Signal, bool, bool) {
		n, changed, drop := w.Narrow(cur.ReplyNotice(), cur.Detail, ref, at, onlyNeedsYou)
		if !changed || drop {
			return supervisequeue.Signal{}, changed, drop
		}
		_, _, cur.Key, _ = n.Address()
		cur.Detail, cur.AgentSendIncomplete, cur.AgentSendTargets, _ = n.Summary()
		cur.At, _, _ = n.Timing()
		cur.PendingPredecessors = nil
		return cur, true, false
	}
	type narrowedEntry struct {
		oldKey string
		rep    supervisequeue.Signal
	}
	narrowedByID := map[string]narrowedEntry{}
	deletedByID := map[string]supervisequeue.Signal{}
	for id, cur := range b.pending {
		if cur.Kind != supervisequeue.SigAgentSendReplies || cur.To != self || w.OwnsTarget(cur.ReplyNotice(), ref) {
			continue
		}
		narrowed, changed, drop := narrow(cur)
		if !changed {
			continue
		}
		b.forgetToldLocked(cur)
		if drop {
			delete(b.pending, id)
			clearEmptyBatchBucketLocked(b, cur.BatchTo)
			deletedByID[id] = cur
		} else {
			b.pending[id] = narrowed
			narrowedByID[id] = narrowedEntry{oldKey: cur.Key, rep: narrowed}
		}
	}

	ctx := context.Background()
	const maxReplyUpdateAttempts = 3
	for range maxReplyUpdateAttempts {
		pendingReplies, ok := s.relays.ReadPendingReplies(ctx, self)
		if !ok {
			s.logf("supervise: could not update pending agent_send_replies after read: %v", relay.ErrUnreadable)
			return
		}
		var updates []relay.ReplyUpdate
		for id, cur := range pendingReplies {
			if w.OwnsTarget(cur.ReplyNotice(), ref) {
				continue
			}
			if entry, ok := narrowedByID[id]; ok && cur.Key == entry.oldKey {
				updates = append(updates, relay.ReplyUpdate{ID: id, ExpectedKey: cur.Key, Next: entry.rep})
				continue
			}
			if del, ok := deletedByID[id]; ok && cur.Key == del.Key {
				updates = append(updates, relay.ReplyUpdate{ID: id, ExpectedKey: cur.Key, Drop: true})
				continue
			}
			if next, changed, drop := narrow(cur); changed {
				updates = append(updates, relay.ReplyUpdate{ID: id, ExpectedKey: cur.Key, Next: next, Drop: drop})
			}
		}
		if len(updates) == 0 {
			return
		}
		applied, conflict, err := s.relays.ApplyReplyUpdates(ctx, self, updates)
		if err != nil {
			s.logf("supervise: could not update pending agent_send_replies after read: %v", err)
			return
		}
		for _, cur := range applied {
			b.forgetToldLocked(cur)
		}
		if !conflict {
			return
		}
	}
}

func (s *Service) retractPendingAgentSendRepliesForTodo(self, todoID string, at time.Time) {
	b := &s.supervise
	w := &s.tasks.replyWaits
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	var retracted []supervisequeue.Signal
	for id, cur := range b.pending {
		if !cur.MatchesReply(id, self, todoID) {
			continue
		}
		delete(b.pending, id)
		clearEmptyBatchBucketLocked(b, cur.BatchTo)
		b.forgetToldLocked(cur)
		retracted = append(retracted, cur)
	}
	removed, err := s.relays.RetractReplies(context.Background(), self, todoID)
	for _, cur := range removed {
		b.forgetToldLocked(cur)
	}
	retracted = append(retracted, removed...)
	if err != nil {
		s.logf("supervise: could not retract pending agent_send_replies for %s: %v", todoID, err)
	}
	if len(retracted) > 0 {
		w.Retract(replyNotices(retracted), at)
	}
}

// agentSendReplyStillValid revalidates a supervisequeue.SigAgentSendReplies signal before rendering or retrying a
// tried queued relay. Untried restored wakes can narrow to only remaining unread targets; tried
// queued relays keep their exact text while unread targets remain and drop once all are handled.
func (s *Service) agentSendReplyStillValid(g supervisequeue.Signal, triedQueued bool) (supervisequeue.Signal, bool) {
	if g.Kind != supervisequeue.SigAgentSendReplies {
		return g, true
	}

	unread, ok := s.tasks.replyWaits.Validate(g.ReplyNotice(), g.Detail, g.AgentSendTracked, !g.Rewound.IsZero(), triedQueued)
	if !ok {
		return supervisequeue.Signal{}, false
	}
	if len(unread) < len(g.AgentSendTargets) {
		detail, incomplete, latest, targets := agentwait.FormatReplyWakeTargets(unread)
		g.Detail, g.AgentSendIncomplete, g.AgentSendTargets = detail, incomplete, targets
		if !latest.IsZero() {
			g.At = latest
		}
	}
	return g, true
}
