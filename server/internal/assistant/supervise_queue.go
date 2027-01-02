package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/leaderdown"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedConversations is the conversations a message waits for.
func (s *Service) queuedConversations(ctx context.Context) []string {
	v, _ := s.relays.ReadSignals(ctx)
	return slices.Collect(maps.Keys(v.Queues))
}

// Outside directions never appear in a session listing to drain a digest queued by an older manager.
func (s *Service) recoverOutsideDirectionDigests(ctx context.Context) {
	here := s.settings(ctx)
	if here.Main == "" {
		return
	}
	moved := false
	for _, from := range s.queuedConversations(ctx) {
		d, _, _ := s.directions().Snapshot(ctx, from)
		if d.Outside != nil && from != here.Main && s.moveOutsideDirectionDigests(ctx, from, here.Main) {
			moved = true
		}
	}
	if moved {
		s.drainConversations(here.MachineID, []string{here.Main})
	}
}

// Move the queued messages in one checkpoint. Queue admission already acknowledged their fingerprints.
func (s *Service) moveOutsideDirectionDigests(ctx context.Context, from, main string) bool {
	moved, err := s.relays.MoveDigests(ctx, from, main)
	if err != nil {
		s.logf("supervise: could not move the outside direction's queue to main: %v", err)
	}
	return moved
}

// Keep the same rendering for initial dispatch and a queue that has waited while tasks changed.
func (s *Service) renderQueuedDigest(ctx context.Context, to string, list []prompts.SuperviseEntry, originalFresh ...bool) string {
	here := s.settings(ctx)
	background := to != here.Main && to == here.BackgroundSupervisor
	leader := background || s.supervisionRoleOf(ctx, to).IsLeader()
	fresh := background && !backgroundKeepsContext(here)
	if len(originalFresh) > 0 {
		fresh = originalFresh[0]
	}
	level := supervisequeue.SupervisionTriage
	if len(list) > 0 && !slices.ContainsFunc(list, func(e prompts.SuperviseEntry) bool { return e.Kind != supervisequeue.SigParkedSummary }) {
		level = supervisequeue.SupervisionInfo
	}
	list = sortEntries(supervisequeue.CoalesceAgentSendReplyEntries(supervisequeue.JoinTurnReports(list)))
	return supervisequeue.RenderSuperviseDigest(level, list, leader, background, here.Prompt.ContextDedup(), fresh, to != here.Main && !leader, escalatedIn(list), askedIn(list), s.quietModeOn(ctx), int(askHoldFor.Minutes()), supervisequeue.SigEscalated, supervisequeue.SigLeaderStuck, supervisequeue.SigOverdue, supervisequeue.SigParkedDue, supervisequeue.SigParkDecided, supervisequeue.SigRecheck, supervisequeue.SigUndecidable, supervisequeue.SigOwnerCannot, supervisequeue.SigCardlessWait, supervisequeue.SigInbox)
}

// splitRound is which of signals, with their entries, one round of conversation to tells, and which wait for the next
// (#52112): no more than its receiver gets whole. final says that the round goes as it is measured. Before that, a signal that
// spares a long message the cut can still leave it, so it does not count.
func (s *Service) splitRound(ctx context.Context, to string, signals []supervisequeue.Signal, entries []prompts.SuperviseEntry, final bool, fresh ...bool) (in, later []int) {
	machine := s.directionMachine(ctx, s.settings(ctx), to)
	return supervisequeue.SplitRound(signals, relay.IsDecision, func(round []int) bool {
		text := s.renderQueuedDigest(ctx, to, supervisequeue.Pick(entries, round), fresh...)
		var told []supervisequeue.Signal
		if final {
			told = supervisequeue.Pick(signals, round)
		}
		return !s.supervisionEventClipped(ctx, machine, to, told, text)
	})
}

// recheckDigestTo honors explicit moves through the same policy as immediate dispatch. Otherwise it preserves
func (s *Service) recheckDigestTo(ctx context.Context, cfg Settings, g supervisequeue.Signal) string {
	t, ok := s.book().Now(g.Todo)
	if g.TaskResultID != "" {
		return g.To
	}
	if g.To != "" || t.Supervision.Assigned() || s.independentFollowup(cfg, g) {
		return s.digestTo(ctx, cfg, g)
	}
	if !ok || t.Supervision == nil || t.Supervision.Supervisor == "" || t.Supervision.Supervisor == cfg.Main || t.Supervision.StateOf(t) == todobook.ReviewNeedsUser && g.Kind != supervisequeue.SigAllStopped {
		return cfg.Main
	}
	switch g.Kind {
	case supervisequeue.SigEscalated, supervisequeue.SigFailed, supervisequeue.SigStarted, supervisequeue.SigLeaderStuck, leaderdown.Kind, supervisequeue.SigStuckEscalated, supervisequeue.SigDirectionIdle:
		return cfg.Main
	}
	return t.Supervision.Supervisor
}

// recheckDigestTarget resolves the delivery conversation for the supervisor preserved by recheckDigestTo.
func (s *Service) recheckDigestTarget(ctx context.Context, cfg Settings, g supervisequeue.Signal) string {
	return s.digestConversation(ctx, cfg, g, s.recheckDigestTo(ctx, cfg, g))
}

// queuedDigestTarget is the conversation signal g of msg, queued for conversation to, belongs in now. An Outbox-owned
func (s *Service) queuedDigestTarget(ctx context.Context, cfg Settings, to string, msg relay.Message, g supervisequeue.Signal) string {
	if g.Kind == supervisequeue.SigAllStopped {
		g.To = s.stopRoute(cfg, g)
		return s.routeTo(ctx, cfg, g, func(id string) bool { return s.backgroundThere(ctx, cfg, id) })
	}
	target := s.recheckDigestTarget(ctx, cfg, g)
	if msg.TodoDeliveryID != "" && target != "" && target != to && s.digestTarget(ctx, cfg, g) == to {
		return to
	}
	return target
}

// Recheck structured queue entries at the last delivery boundary. Unknown task state keeps the original queue.
func (s *Service) recheckQueuedDigest(ctx context.Context, to string, msg relay.Message) (relay.Message, bool, bool) {
	next, stale, keep, _ := s.recheckQueuedDigestDetailed(ctx, to, msg)
	return next, stale, keep
}

// recheckQueuedDigestDetailed is recheckQueuedDigest, additionally reporting triedMismatch when a tried/doubted
func (s *Service) recheckQueuedDigestDetailed(ctx context.Context, to string, msg relay.Message) (relay.Message, bool, bool, bool) {
	merged := false
	next, stale, keep, mismatch := s.recheckQueuedDigestAtDetailed(ctx, to, msg, false, nil, &merged)
	if keep && merged {
		// An absorbed sibling can require a retry even when the selected head is ready.
		return s.recheckQueuedDigestAtDetailed(ctx, to, msg, false, nil, nil)
	}
	return next, stale, keep, mismatch
}

// recheckQueuedDigestAt is recheckQueuedDigest, optionally for a queued message behind the head. The timeout sweep
func (s *Service) recheckQueuedDigestAt(ctx context.Context, to string, msg relay.Message, anywhere bool, change func(supervisequeue.Signal) (supervisequeue.Signal, bool)) (relay.Message, bool, bool) {
	next, stale, keep, _ := s.recheckQueuedDigestAtDetailed(ctx, to, msg, anywhere, change, nil)
	return next, stale, keep
}
func (s *Service) legacySupervisionAllStaleFor(ctx context.Context, cfg Settings, to, text string) bool {
	ids := supervisequeue.LegacyTodoIDs(legacySuperviseEntryIDRe.FindAllStringSubmatch(text, -1))
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		t, ok := s.book().Now(id)
		if !ok || t.ClosedForGood() || (t.Supervision != nil && t.Supervision.Assigned() && s.effectiveSupervisor(ctx, cfg, t) != to) {
			continue
		}
		return false
	}
	return true
}
func (s *Service) dropAnywhereSupervision(ctx context.Context, to string, msg relay.Message) bool {
	_, dropped := s.relays.ReviseDigest(ctx, to, false, relay.DigestChange{Original: msg, Anywhere: true})
	return dropped
}

func (s *Service) supervisionAlreadyToldTarget(ctx context.Context, from, target string, e prompts.SuperviseEntry, g supervisequeue.Signal, msgAt time.Time) bool {
	s.supervise.dedupMu.Lock()
	defer s.supervise.dedupMu.Unlock()
	return s.toldTargetLocked(ctx, from, target, e, g, msgAt)
}

func (s *Service) toldTargetLocked(ctx context.Context, from, target string, e prompts.SuperviseEntry, g supervisequeue.Signal, msgAt time.Time) bool {
	g.To = target
	keyTarget, hashTarget := digestFingerprint(e, g)
	alt := g
	alt.To = from
	if alt.Recipient != "" {
		alt.Recipient = from
	}
	source, _ := digestFingerprint(e, alt)
	var review, reviewHash, epoch string
	if g.Kind == supervisequeue.SigReview {
		g.Recipient = target
		review, reviewHash = digestFingerprint(e, g)
	}
	if g.IsStop() {
		epoch = supervisequeue.AssignmentSlot(g.Todo)
	}
	return supervisequeue.ToldTarget(ctx, s.store(), superviseDedupKey, s.supervise.dedup, keyTarget, hashTarget, source, review, reviewHash, epoch, msgAt, readFingerprint)
}

func (s *Service) recheckQueuedDigestAtDetailed(ctx context.Context, to string, msg relay.Message, anywhere bool, change func(supervisequeue.Signal) (supervisequeue.Signal, bool), merged *bool) (relay.Message, bool, bool, bool) {
	if msg.ReviewRefusal != "" {
		return msg, false, true, false // only the ledger write can retire this receipt
	}
	if msg.Signals == "" {
		if legacySuperviseEntryIDRe.MatchString(msg.Text) {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				return msg, false, true, false
			}
			if s.legacySupervisionAllStaleFor(ctx, s.settings(ctx), to, msg.Text) {
				if anywhere {
					if !s.dropAnywhereSupervision(ctx, to, msg) {
						return msg, false, true, false
					}
					s.publish(ctx)
				}
				return msg, true, false, false
			}
		}
		return msg, false, false, false
	}
	signals, valid := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
	if !valid || len(signals) == 0 {
		return msg, false, true, false
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return msg, false, true, false
	}
	now := time.Now()
	tried := !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero()
	var absorbed []relay.Message
	var backlogMeta supervisequeue.BacklogMeta
	var compactStats supervisequeue.Stats
	if merged != nil && !tried {
		v, _ := s.relays.ReadSignals(ctx)
		if q := v.Queues[to]; len(q) > 0 && relay.SameValue(q[0], msg) {
			fits := supervisequeue.OneRound()
			if compacted, abs, meta, stats := supervisequeue.CollectBacklog(q, func(m relay.Message) ([]supervisequeue.Signal, bool) {
				waiting, ok := m.Backlog(v.InDoubt(to, m))
				return waiting, ok && fits(waiting)
			}, func(m relay.Message) supervisequeue.QueueItemMeta {
				return supervisequeue.DescribeQueueItem(m.QueuedAt, m.At, m.Depth, m.Urgent, m.DecisionAt)
			}, supervisequeue.Signal.Meta, supervisequeue.MergeTwoSignals); len(compacted) > 0 {
				signals, absorbed, backlogMeta, compactStats = compacted, abs, meta, stats
				*merged = len(absorbed) > 0
			}
		}
	}
	var deferred, withdrawn []supervisequeue.Signal
	if !tried {
		before := len(signals)
		signals = slices.DeleteFunc(signals, func(g supervisequeue.Signal) bool { return s.routineSignalSuppressed(g, now) })
		if dropped := before - len(signals); dropped > 0 {
			s.logf("supervise: %d queued routine signal(s) suppressed by task state or recent owner input", dropped)
		}
		signals, deferred = s.partitionFinalWakeSignals(ctx, signals, now, "drain")
	}
	// A tried message cannot change its text or identity; do not let wake partitioning strand it at the queue head.
	ctx, signals, unresolved := s.allStoppedBatch(ctx, signals)
	here, web := s.settings(ctx), s.webBase(ctx)
	groups := map[string][]supervisequeue.Signal{}
	entries := map[string][]prompts.SuperviseEntry{}
	for i, g := range signals {
		signals[i] = s.currentSupervisorSignal(g)
		signals[i].QueuedCopy = true
	}
	if !tried {
		signals, _ = supervisequeue.CompactSignals(signals, supervisequeue.Signal.Meta, supervisequeue.MergeTwoSignals)
	} else {
		signals = supervisequeue.MergeSignals(nil, signals)
	}
	ctx = supervisequeue.WithQueuedNoticeBatch(ctx, turnSaidBatch(signals))
	for _, g := range signals {
		if s.externalRunFollowUpPaused(ctx, g) {
			continue // the outbox still owns the follow-up
		}
		if g.TaskResultID != "" || g.OrdinaryTaskReview() {
			if current, err := s.taskResultSignalCurrent(ctx, g); err != nil {
				return msg, false, true, false
			} else if !current {
				continue
			}
		}
		if live, err := s.todoSignalLive(ctx, g); err != nil {
			return msg, false, true, false
		} else if !live {
			continue
		}
		if t, ok := s.book().Now(g.Todo); ok && t.DoneAt == nil && g.Kind == supervisequeue.SigNeedsYou {
			if _, known := s.taskNeedsRecheck(ctx, t); !known {
				return msg, false, true, false
			}
		}
		if g.Kind == supervisequeue.SigTodoReady {
			if t, ok := s.book().Now(g.Todo); ok && t.DoneAt == nil {
				if _, _, err := s.checkTodoAfterReady(ctx, t); err != nil {
					return msg, false, true, false
				}
			}
		}
		if g.Kind == supervisequeue.SigPRMerged {
			if t, ok := s.book().Now(g.Todo); ok && t.DoneAt == nil {
				if _, _, err := s.checkUnparkedPRMerged(ctx, t, g.PRURL); err != nil {
					return msg, false, true, false
				}
			}
		}
		if g.Kind == supervisequeue.SigParentCloseout {
			if t, ok := s.book().Now(g.Todo); ok && t.DoneAt == nil {
				if _, _, _, err := s.checkParentCloseoutReady(ctx, t); err != nil {
					return msg, false, true, false
				}
			}
		}
		if g.Kind == supervisequeue.SigCoveredByDone {
			// The look-back is valid as long as the covering task is terminal; the digest entry revalidates exact state.
			if g.CoveredByDone != nil && g.CoveredByDone.HealthReason == "" {
				if target, ok := s.book().Now(g.CoveredByDone.TargetID); ok {
					if !(target.DoneAt != nil || target.Cancelled() || target.StartError != "") {
						continue
					}
				}
			}
		}
		var e prompts.SuperviseEntry
		var ok, retry bool
		if g.Kind == supervisequeue.SigAdmissionWait || g.MatterWake() || g.BgJob != nil || g.TodoV2Wake() {
			e, ok, retry = s.digestEntryForCurrentSignal(ctx, g, web)
		} else {
			if g.Kind == supervisequeue.SigCardlessWait && s.cardlessDigestShouldRetry(g) {
				return msg, false, true, false
			}
			if !tried && g.DriftCheck != "" {
				if t, ok := s.book().Now(g.Todo); !ok || !s.driftCheckStillValid(ctx, to, t, prompts.SuperviseEntry{}, g) {
					clearSignalDriftCheck(&g)
				}
			}
			e, ok, retry = s.digestEntryRecheck(ctx, g, web, tried) // retry: an Inbox item or wake whose task's PR roles are unread now
			retry = retry || !ok && g.Kind == supervisequeue.SigAsk && s.fleet.cards.WakeInFlight(g.Todo, g.To)
		}
		if retry {
			return msg, false, true, false
		} else if !ok && !tried && g.Kind == supervisequeue.SigAllStopped {
			withdrawn = append(withdrawn, g)
		} else if ok {
			if g.Kind == supervisequeue.SigAsk {
				g.Cards = e.Asks
			}
			// A worker reassigned to an Agent needs the ordinary dispatcher, not assistant.send to its old conversation.
			if _, handled, _ := s.leaderRoute(g); handled {
				return msg, false, true, false
			}
			if change != nil {
				if changed, replace := change(g); replace {
					g = changed
					if e, ok, retry = s.digestEntryRecheck(ctx, g, web, tried); retry {
						return msg, false, true, false
					} else if !ok {
						continue
					}
				}
			}
			// Unsent legacy Main notices need the same cold start and grant as a fresh digest.
			if !tried && !msg.DeliveryQueued && to == here.Main && s.independentFollowup(here, g) {
				deferred = append(deferred, g)
				continue
			}
			target := s.queuedDigestTarget(ctx, here, to, msg, g)
			if target == "" {
				unresolved = append(unresolved, g)
				continue
			}
			if !tried && (e.DriftCheck != "" || g.DriftCheck != "") {
				if t, ok := s.book().Now(g.Todo); !ok || !s.driftCheckStillValid(ctx, target, t, e, g) {
					e.DriftCheck = ""
					clearSignalDriftCheck(&g)
				}
			}
			g.RenderedDetail = supervisequeue.ReceiptDetail(e)
			groups[target] = append(groups[target], g)
			entries[target] = append(entries[target], e)
		}
	}
	// Retry an absorbed sibling separately. Only split a single untried head with work ready here.
	if tried && len(unresolved) > 0 && len(groups[to]) > 0 {
		return msg, false, true, true
	}
	if len(unresolved) > 0 && (anywhere || len(absorbed) > 0 || len(groups[to]) == 0) {
		return msg, false, true, false
	}
	for _, g := range unresolved {
		g.RetryHold = g.RetryHold.Defer(now, time.Time{}, "")
		deferred = append(deferred, g)
	}
	if len(groups) == 0 && len(deferred) == 0 && len(withdrawn) == 0 {
		if anywhere {
			if !s.dropAnywhereSupervision(ctx, to, msg) {
				return msg, false, true, false
			}
			s.publish(ctx)
			return msg, true, false, false
		}
		if len(absorbed) > 0 {
			if _, pruned := s.relays.ReviseDigest(ctx, to, true, relay.DigestChange{Original: msg, Next: &msg, Absorbed: absorbed}); !pruned {
				return msg, false, true, false
			}
			s.logf("supervise: pruned %d stale queued digest(s) for %s (%d duplicate, %d superseded)", len(absorbed)+1, short(to), compactStats.FoldedDuplicates(), compactStats.PrunedSuperseded())
		}
		return msg, true, false, false
	}
	next := msg
	next.OnceID = relay.MessageID(to, msg)
	next.Signals = supervisequeue.EncodeSignals(groups[to])
	next.DecisionImageRefs = taskapp.EncodeSignalImageRefs(groups[to], func(g supervisequeue.Signal) (string, string) { return g.Todo, g.DecisionImageAskKey })
	fresh := prompts.IsSuperviseRound(msg.Text)
	var behind *relay.Message
	if len(groups[to]) > 0 {
		round, told := groups[to], entries[to]
		if !tried && !anywhere && msg.DecisionImageRefs == "" && !msg.Withdrawn && !msg.DeliveryQueued {
			in, later := s.splitRound(ctx, to, round, told, true, fresh)
			if len(later) > 0 {
				m, rest := next, supervisequeue.Pick(round, later)
				m.OnceID, m.TodoDeliveryID = "", "" // a round of its own has its own delivery ids
				m.ClearAttemptState()
				m.Signals, m.Urgent = supervisequeue.EncodeSignals(rest), relay.AnyDecision(rest)
				m.Text = s.renderQueuedDigest(ctx, to, supervisequeue.Pick(told, later), fresh)
				m = m.Tracked(to)
				behind = &m
				round, told = supervisequeue.Pick(round, in), supervisequeue.Pick(told, in)
				next.Signals = supervisequeue.EncodeSignals(round)
			}
		}
		next.Text = s.renderQueuedDigest(ctx, to, told, fresh)
		next.Urgent = relay.AnyDecision(round)
		next = next.Tracked(to)
	}
	if len(absorbed) > 0 {
		supervisequeue.ApplyBacklog((*relay.Stored)(&next), backlogMeta, msg.Urgent, now)
		if behind != nil {
			supervisequeue.ApplyBacklog((*relay.Stored)(behind), backlogMeta, msg.Urgent, now)
		}
	}
	// Render before taking the queue lock: rendering may read other service state.
	moved := map[string]relay.Message{}
	movedSignals := map[string][]supervisequeue.Signal{}
	for target, list := range groups {
		if target == to {
			continue
		}
		seen, _ := s.relays.ReadSignals(ctx)
		s.supervise.mu.Lock()
		livePending := maps.Clone(s.supervise.pending)
		s.supervise.mu.Unlock()
		var filtered []supervisequeue.Signal
		var filteredEntries []prompts.SuperviseEntry
		for i, g := range list {
			gm := g
			gm.To = target
			if gm.Kind == supervisequeue.SigAllStopped {
				gm.RetryHold = gm.RetryHold.RememberRoute(target, here.BackgroundSupervisor)
			}
			if gm.Recipient != "" && gm.Recipient != target && (gm.Kind == supervisequeue.SigReview ||
				gm.Kind == supervisequeue.SigFailed && target == here.BackgroundSupervisor && s.independentFollowup(here, g)) {
				gm.Recipient = target
			}
			if seen.Told(target, gm, livePending) ||
				s.supervisionAlreadyToldTarget(ctx, to, target, entries[target][i], gm, msg.At) {
				continue
			}
			filtered = append(filtered, gm)
			filteredEntries = append(filteredEntries, entries[target][i])
		}
		if len(filtered) == 0 {
			continue // the target already owns these signals, so no new send is needed
		}
		if tried {
			// The original receipt can still arrive. Keep its address and identity.
			return msg, false, true, true
		}
		m := msg
		m.OnceID, m.Withdrawn = "", false
		m.ClearAttemptState()
		m.Text = s.renderQueuedDigest(ctx, target, filteredEntries)
		m.Signals, m.Urgent = supervisequeue.EncodeSignals(filtered), relay.AnyDecision(filtered)
		m.DecisionImageRefs = taskapp.EncodeSignalImageRefs(filtered, func(g supervisequeue.Signal) (string, string) { return g.Todo, g.DecisionImageAskKey })
		moved[target], movedSignals[target] = m.Tracked(target), filtered
	}
	revision := relay.DigestChange{Original: msg, Absorbed: absorbed, Anywhere: anywhere, Untouched: len(unresolved) > 0 || len(withdrawn) > 0,
		Moved: moved, Signals: movedSignals, Deferred: deferred, Released: withdrawn}
	if len(groups[to]) > 0 {
		revision.Next, revision.Rest, revision.Rewords = &next, behind, tried && (next.Text != msg.Text || len(groups) > 1)
	}
	// Moves, the rewritten source and the deferred signals are saved together, before anything can send the new payload.
	rev, saved := s.relays.ReviseDigest(ctx, to, !anywhere, revision)
	if !saved {
		return msg, false, true, rev.Frozen
	}
	if compactStats.Changed() {
		s.logf("supervise: compacted %d queued digest(s) for %s (%d duplicate, %d superseded)", compactStats.AbsorbedMessages()+1, short(to), compactStats.FoldedDuplicates(), compactStats.PrunedSuperseded())
	}
	if len(rev.Moved) > 0 || (len(groups[to]) == 0 && anywhere) {
		s.publish(ctx)
	}
	if len(withdrawn) > 0 || len(rev.Moved) > 0 || len(rev.Deferred) > 0 {
		s.reconcileStops(ctx)
	}
	s.restoreDrainedWakeSignals(ctx, slices.DeleteFunc(rev.Deferred, supervisequeue.Signal.IsStop), web, now)
	return next, len(groups[to]) == 0, false, false
}
func (s *Service) recheckSupervisionWhere(ctx context.Context, convs []string, match func(relay.Message) bool) {
	var candidates []staleSupervisorRelay
	v, _ := s.relays.ReadSignals(ctx)
	for to, queue := range v.Queues {
		if convs != nil && !slices.Contains(convs, to) || v.Held(to) {
			continue
		}
		for _, m := range queue {
			if m.Tool == relay.SuperviseTool && !m.Withdrawn && match(m) {
				candidates = append(candidates, staleSupervisorRelay{to: to, msg: m})
			}
		}
	}
	for _, c := range candidates {
		s.recheckQueuedDigestAt(ctx, c.to, c.msg, true, nil)
	}
}
func (s *Service) retireStaleSupervisionForTodo(ctx context.Context, todoID string) {
	if todoID == "" {
		return
	}
	s.recheckSupervisionWhere(ctx, nil, func(m relay.Message) bool {
		inDoubt := !m.TriedAt.IsZero() || !m.DoubtedAt.IsZero() || m.DeliveryQueued
		if sigs, ok := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals); ok && len(sigs) > 0 {
			hasTodo := slices.ContainsFunc(sigs, func(g supervisequeue.Signal) bool { return g.Todo == todoID })
			hasOther := slices.ContainsFunc(sigs, func(g supervisequeue.Signal) bool { return g.Todo != todoID })
			return hasTodo && (!inDoubt || !hasOther)
		}
		return m.Signals == "" && !inDoubt && strings.Contains(m.Text, todoID)
	})
}
func (s *Service) recheckSetupBlockedSupervision(ctx context.Context) {
	if convs := s.relays.SetupTargets(); len(convs) > 0 {
		s.recheckSupervisionWhere(ctx, convs, func(relay.Message) bool { return true })
	}
}

// restoreDrainedWakeSignals runs only after the durable queue rewrite and outbox restoration have committed together.
func (s *Service) restoreDrainedWakeSignals(ctx context.Context, deferred []supervisequeue.Signal, web string, now time.Time) {
	if len(deferred) == 0 {
		return
	}
	s.supervise.dedupMu.Lock()
	defer s.supervise.dedupMu.Unlock()
	deferred, err := s.releaseSupervision(ctx, deferred, web)
	if err != nil {
		s.logf("supervise: deferred release: %v", err)
		return
	}
	if len(deferred) == 0 {
		return
	}
	s.tasks.turns.RetractTold(ctx, turnReceipts(deferred))
	for i := range deferred {
		deferred[i].QueuedCopy, deferred[i].BatchTo, deferred[i].BatchUntil = false, "", time.Time{}
	}
	s.restoreDigest(deferred, now, time.Time{})
}

// Read the payload that is actually queued, rather than the last in-memory digest (which may have drained).
func (s *Service) queuedDigestSignals(to string) []supervisequeue.Signal {
	signals, _ := s.queuedDigest(to)
	return signals
}

// queuedDigest is the signals of the supervision message that waits for to and takes in what is raised next, and those
// signals as it carries them (ReplaceDigest). One that has a delivery of its own to account for is passed over while
// another waits behind it, so that a second one does not start a third (#52112).
func (s *Service) queuedDigest(to string) (signals []supervisequeue.Signal, carried string) {
	// A pre-signals relay has no structured payload, so retain the legacy book's fallback without nesting the locks in
	s.supervise.mu.Lock()
	legacy := slices.Clone(s.supervise.queued[to])
	s.supervise.mu.Unlock()
	v, _ := s.relays.ReadSignals(context.Background())
	first := ""
	for i, msg := range v.Queues[to] {
		if msg.Tool != relay.SuperviseTool || i == 0 && v.Sending(to) { // on its way: ReplaceDigest leaves it too
			continue
		}
		if msg.Signals == "" && first == "" {
			return legacy, ""
		}
		if waiting, ok := msg.Backlog(false); ok {
			return waiting, msg.Signals
		}
		first = cmp.Or(first, msg.Signals)
	}
	signals, _ = supervisequeue.DecodeSignals[supervisequeue.Signal](first)
	return signals, first
}

// noteToldSignals keeps what supervision message msg told, for raiseRewound: without the words, which may be what the model refused.
func (s *Service) noteToldSignals(ctx context.Context, to string, msg relay.Message, signals []supervisequeue.Signal) {
	told := map[string]json.RawMessage{}
	relayID := relay.MessageID(to, msg)
	for _, g := range signals {
		if g.Kind == supervisequeue.SigFailed && !g.Remedying && s.isBackground(ctx, to) && s.independentFollowup(s.settings(ctx), g) {
			if t, ok := s.book().Now(g.Todo); ok && t.FailedStart() && !t.DoneAt.After(g.FailedGeneration()) {
				if g.To == to {
					s.rememberLegacyBackground(to, []supervisequeue.Signal{g})
				}
				s.supervise.mu.Lock()
				s.supervise.retryReceipts.Record(to, relayID, g.Todo, *t.DoneAt)
				s.supervise.mu.Unlock()
			}
		}
		g.Detail, g.Ask, g.DriftCheck, g.ExternalSource, g.BreakerNote, g.TaskResultID = "", "", "", "", "", ""
		g.Evidence, g.Cards, g.Decision, g.Breaker, g.Deliveries, g.Rewound, g.Untold = nil, nil, nil, nil, nil, time.Time{}, false
		if in := g.Inbox; in != nil {
			g.Inbox = &prompts.SuperviseInbox{Item: in.Item, URL: in.URL, ToAgent: in.ToAgent, AfterAcceptance: in.AfterAcceptance, PRs: in.PRs}
		}
		told[g.Own()], _ = json.Marshal(g) // one Agent's does not take the place of another's
	}
	s.logicalHistory().NoteTold(ctx, to, relayID, cmp.Or(msg.TriedAt, msg.At), told)
}

// raiseRewound raises signal raw again: a rewind took out the message that told it. While one of its task and kind waits anywhere, it
// says false and is asked again: by then that one was told, or was held back as told before. So it does while the computer of the Agent
// it names does not answer, as nobody knows then whether it still stands. digestMu is held.
func (s *Service) raiseRewound(ctx context.Context, _ string, raw json.RawMessage, told time.Time) bool {
	var g supervisequeue.Signal
	err := json.Unmarshal(raw, &g)
	g.Rewound, g.Untold = told, true
	if _, valid := s.agentSendReplyStillValid(g, false); err != nil || !valid || !s.supervisionAllowed(ctx, g) {
		return true
	}
	if t, _ := s.book().Now(g.Todo); s.agentAway(ctx, t, g) {
		return false
	}
	if g.Machine != "" {
		g.Machine = s.canonical(g.Machine)
	}
	s.restoreSupervisePending(ctx)
	v, loaded := s.relays.ReadSignals(ctx)
	_, waits := v.Pending[g.ID()]
	for _, signals := range v.Digests() {
		waits = waits || slices.ContainsFunc(signals, func(q supervisequeue.Signal) bool { return q.ID() == g.ID() })
	}
	return loaded && !waits && s.signalReplacing(nil, g)
}

// agentAway says the Agent g names is still one of t's, and its computer does not answer. What was listed before it went off is no answer.
func (s *Service) agentAway(ctx context.Context, t todobook.Todo, g supervisequeue.Signal) bool {
	if !slices.ContainsFunc(t.Agents, func(a todobook.TodoAgent) bool { return a.Active() && a.SessionID == g.Session }) {
		return false
	}
	list, _, complete, err := s.sessionsMutedWithCompleteness(ctx, g.Machine)
	return !complete && !errors.Is(err, ErrNoDevice) && !slices.ContainsFunc(list, func(c proto.Session) bool {
		return c.SessionID == g.Session && c.Status != proto.StatusUnknown && c.Status != proto.StatusOffline
	})
}

// rewoundEntry is a signal whose message was rewound away, while it stands: the task's title, the signal and the link.
func (s *Service) rewoundEntry(ctx context.Context, g supervisequeue.Signal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, _ := s.book().Now(g.Todo)
	agents := s.taskAgents(ctx, t)
	agents = todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents))
	if g.Todo == "" { // it is about a direction's own conversation
		if closed, known := (&directionIdleHost{Base: s, s: s}).Closed(ctx, g.RaisedBy); closed || !known {
			return prompts.SuperviseEntry{}, false, !known
		}
		lead, _ := s.session(ctx, cmp.Or(g.Machine, s.directionMachineNow(ctx, g.RaisedBy)), cmp.Or(g.Session, g.RaisedBy))
		agents = []proto.Session{lead}
	}
	agents = supervisequeue.TurnsOnly(agents, roundbind.IsStandaloneCompactionRow)
	by := supervisequeue.SettledBy(g.Kind, g.Kind == supervisequeue.SigIdle && g.Handoff || g.Unreachable || strings.HasPrefix(g.Key, nodeRecoveryKeyPrefix),
		g.InboxForwardFailed() || g.Kind == supervisequeue.SigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled")
	v := cmp.Or(t.Supervision, &todobook.Supervision{})
	reviewed := slices.ContainsFunc(v.Reviews, func(r todobook.TaskReview) bool { return r.By == "" && r.At.After(g.Rewound) })
	wrote := v.FollowedUpAt != nil && v.FollowedUpAt.After(g.Rewound)
	if s.agentAway(ctx, t, g) { // it went off since this was raised: no other Agent stands in for it
		agents, wrote = nil, wrote && len(t.Agents) == 1
	}
	if by.Settled(reviewed, wrote, agents, s.canonical(g.Machine), g.Session, g.Rewound) {
		return prompts.SuperviseEntry{}, false, false
	}
	g.Rewound, g.QueuedCopy = time.Time{}, true
	e, ok, retry := s.digestEntryRecheck(ctx, g, web, true)
	return e.AfterRewind(), ok, retry
}

// tellRewound leaves sender a quiet notice that its message was rewound away in conversation to.
func (s *Service) tellRewound(ctx context.Context, sender, to, id string, sent time.Time) bool {
	_, kept := s.keepRelayLater(sender, relay.Message{From: to, FromTitle: s.originDisplayName(ctx, s.settings(ctx), to), Tool: cardRelayRefusal, OnceID: "rewound:" + id, At: time.Now().UTC(),
		Text: i18n.T(s.lang(ctx), "assistant-conversations.relay_rewound", i18n.Args{"time": sent.In(s.location(ctx)).Format("01-02 15:04")})})
	_, deleted, _ := s.deletedConversation(ctx, "", sender)
	return kept || deleted
}
