package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
)

const superviseDedupKey = "assistant.supervision_dedup"
const superviseDedupWindow = 30 * time.Minute

type superviseFingerprint struct {
	Hash      string    `json:"hash"`
	At        time.Time `json:"at"`
	Key       string    `json:"key,omitempty"` // the stretch reserved by this fingerprint; empty before #5732
	Permanent bool      `json:"permanent,omitempty"`
	// Task-bound history survives until close, except routine notices with an active digest window.
	Todo    string `json:"todo,omitempty"`
	Routine bool   `json:"routine,omitempty"`
	// Stagnation is scoped to a task phase even with routine deduplication enabled.
	Stale bool `json:"stale,omitempty"`
}

func digestFingerprint(e prompts.SuperviseEntry, g supervisequeue.Signal) (string, string) {
	if j := g.BgJob; j != nil {
		return supervisequeue.JobFingerprint(string(j.JobID), g.Kind, g.To, g.Key, j.IncidentSeq, j.Reminder)
	}
	if g.SupervisorFollowUp() {
		// Each worker's assignment is new custody, even when its question has exactly the same wording.
		return supervisequeue.SourceFingerprint(g.Key, g.Todo, g.Machine, g.Session, g.Kind, "supervisor-follow-up")
	}
	if g.Kind == supervisequeue.SigReport && (g.GenerationKey != "" || g.DeliveryAssociationPR != "" || strings.HasPrefix(g.Key, "missing-delivery-pr:")) {
		// Isolated reports and retractable sources need their own acknowledgment even for identical wording.
		return supervisequeue.SourceFingerprint(g.Key, g.ID())
	}
	if g.TaskResultID != "" {
		return supervisequeue.SourceFingerprint(g.Key, g.Todo, g.Kind, g.TaskResultID)
	}
	if g.Kind == supervisequeue.SigIdle && g.Handoff {
		return supervisequeue.HandoffFingerprint(g.Todo, g.Kind, g.Key)
	}
	if g.TodoV2Wake() || g.Kind == supervisequeue.SigForegroundStalled {
		// Keep the latest episode in each slot. Rendered wording can change on retries.
		return supervisequeue.EpisodeFingerprint(g.ID(), g.Key)
	}
	if g.Kind == supervisequeue.SigStaleTodo || g.Kind == supervisequeue.SigReviewNudge || g.Kind == supervisequeue.SigAcceptanceRecheck || g.Kind == supervisequeue.SigAdmissionWait || g.Kind == supervisequeue.SigTodoReady || g.Kind == supervisequeue.SigParentCloseout || g.Kind == supervisequeue.SigCoveredByDone || g.Kind == supervisequeue.SigOutageRecovery || g.Kind == supervisequeue.SigTopicFollowup || g.Kind == supervisequeue.SigOrphaned && g.WorkerSet != "" {
		// One durable wake per to-do and source episode, independent of restarts, sweeps or rendered wording.
		return supervisequeue.SourceFingerprint(g.Key, g.Todo, g.Kind)
	}
	if g.Kind == supervisequeue.SigParkedSummary {
		key, _ := json.Marshal([]string{g.Todo, g.Kind, g.To})
		day, _, _ := strings.Cut(g.Key, "|")
		return string(key), day // replacement parks and wording cannot produce a second summary that day
	}
	if g.Kind == supervisequeue.SigParkContactDue || g.Kind == supervisequeue.SigParkPRReviewDue || g.Kind == supervisequeue.SigPRConflict || g.Kind == supervisequeue.SigDraftPR || g.Kind == supervisequeue.SigPREvent || g.Kind == supervisequeue.SigPRMerged || g.Kind == supervisequeue.SigNeedsUserExternalInfo ||
		g.Kind == supervisequeue.SigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.InboxForwardFailed() {
		// Keep every task/PR/head and needs_user external-info signal independently across sweeps and restarts.
		return supervisequeue.EventFingerprint(g.Todo, g.Kind, g.Key)
	}
	if g.ExternalPRReview() {
		return supervisequeue.ReviewFingerprint(g.Todo, g.Kind, g.Key, g.Recipient)
	}
	includeKey := keyIsNews(g.Kind) || g.ParkWake || (g.Kind == supervisequeue.SigOrphaned && strings.HasPrefix(g.Key, nodeRecoveryKeyPrefix))
	keyOnly := g.MatterWake() || g.Kind == supervisequeue.SigLoopNoop || g.Kind == supervisequeue.SigStuckEscalated
	return supervisequeue.AgentFingerprint(e, g.Todo, g.Machine, g.Session, g.Kind, g.Report, g.To, g.Recipient,
		g.Detail, g.Key, g.StalledShell, includeKey, keyOnly)
}

func keyIsNews(kind string) bool { return supervisequeue.IsKeyNewsKind(kind) }

func keptUntilChange(g supervisequeue.Signal) bool {
	return supervisequeue.IsKeptUntilChange(g.Kind, g.Report, g.Key)
}

type supervisionDelivery int

const (
	digestDelivery supervisionDelivery = iota
	leaderDelivery
	leaderResumeDelivery
)

// Reserve before dispatch under dedupMu. Roll back if both delivery and admission fail.
func (s *Service) reserveSupervision(ctx context.Context, entries []prompts.SuperviseEntry, signals []supervisequeue.Signal, now time.Time, dir ...*supervisequeue.DirectionReserveTarget[supervisequeue.Signal]) ([]prompts.SuperviseEntry, []supervisequeue.Signal, func(), error) {
	return s.reserveSupervisionDelivery(ctx, entries, signals, now, digestDelivery, dir...)
}

// Only the exact job incident or reminder is covered by a queued copy.
func queuedSignalKey(g supervisequeue.Signal) [3]string {
	if g.Kind == supervisequeue.SigAllStopped {
		return [3]string{g.Recipient, g.ID(), g.Key}
	}
	key := g.Key
	if j := g.BgJob; j != nil {
		key = fmt.Sprintf("%s#%d#%d", key, j.IncidentSeq, j.Reminder)
	}
	return [3]string{g.To, g.ID(), key}
}

// Offline reservations stay local until confirmation. The node attempt has its own durable evidence.
func (s *Service) reserveSupervisionDelivery(ctx context.Context, entries []prompts.SuperviseEntry, signals []supervisequeue.Signal, now time.Time, delivery supervisionDelivery, dir ...*supervisequeue.DirectionReserveTarget[supervisequeue.Signal]) ([]prompts.SuperviseEntry, []supervisequeue.Signal, func(), error) {
	return s.reserveBatch(ctx, entries, signals, now, delivery, nil, dir...)
}

func (s *Service) reserveBatch(ctx context.Context, entries []prompts.SuperviseEntry, signals []supervisequeue.Signal, now time.Time, delivery supervisionDelivery, eligible *[]supervisequeue.Signal, dir ...*supervisequeue.DirectionReserveTarget[supervisequeue.Signal]) ([]prompts.SuperviseEntry, []supervisequeue.Signal, func(), error) {
	b := &s.supervise
	history, next, err := supervisequeue.LoadHistory(ctx, s.store(), &s.tasks.judging, superviseDedupKey, &b.dedup)
	if err != nil {
		return nil, signals, nil, err
	}
	previous := b.dedup
	cfg := s.settings(ctx)
	policy := supervisionDigestPolicyOf(cfg)
	window := superviseDedupWindow
	if policy.Enabled {
		window = policy.DedupWindow
	}
	dirWindow := supervisequeue.EffectiveDirectionDenoiseWindow(policy.Enabled, policy.DedupWindow)
	supervisequeue.PruneHistory(next, now, window, dirWindow, policy.Enabled, func(f superviseFingerprint) (time.Time, bool) {
		return f.At, f.Permanent || f.Stale || f.Todo != "" && (!f.Routine || !policy.Enabled)
	})
	var out []prompts.SuperviseEntry
	var kept []supervisequeue.Signal
	var outKeys []string
	// The pending row distinguishes a reservation from a confirmed delivery.
	v, ok := s.relays.ReadSignals(ctx)
	if !ok {
		return nil, signals, nil, errors.New("load supervision outbox")
	}
	pending, open := v.Pending, v.Open()
	queued, onWay := make(map[[3]string]bool), []supervisequeue.Signal{}
	batchTurn := map[string]superviseFingerprint{}
	for msg, batch := range v.Digests() {
		for _, g := range batch {
			if g.IsStop() && !open.Current(g.Todo, g.Generation, msg.TriedAt, msg.DoubtedAt, msg.At, next[supervisequeue.AssignmentSlot(g.Todo)].At) {
				continue
			}
			if g.Key != "" && !msg.Withdrawn {
				queued[queuedSignalKey(g)] = true
				onWay = append(onWay, g)
			}
		}
	}
	var blocked []supervisequeue.Signal
	upgraded := supervisequeue.PruneReleased(next, open, readFingerprint)
	var resumingIDs [][2]string
	resuming := delivery == leaderResumeDelivery
	for i, entry := range entries {
		if g := &signals[i]; (*g).IsStop() {
			owner := pending[g.ID()].StopOwnership()
			g.ReservedFrom = &owner
		}
		if g := signals[i]; !g.IsStop() {
			since := next[supervisequeue.AssignmentSlot(g.Todo)].At
			signals[i].RetryEpoch = since
			if open.HoldsMember(g.Todo, g.ID(), g.Key, since) {
				blocked = append(blocked, g)
				continue
			}
			if supervisequeue.MemberDelivered(next, g.Todo, g.ID(), g.Key, g.At, since, readFingerprint) {
				slot, hash := digestFingerprint(entry, g)
				if seen := next[slot]; seen.Key == g.Key && seen.Hash == hash {
					seen.Key = ""
					next[slot], upgraded = seen, true
				}
				continue
			}
		}
		if signals[i].HasTodoDelivery() && !signals[i].IsStop() {
			out, kept, outKeys = append(out, entry), append(kept, signals[i]), append(outKeys, "")
			continue
		}
		if g := signals[i]; g.Kind == supervisequeue.SigAllStopped && open.Blocks(g.Todo, g.Key, g.Recipient, next[supervisequeue.AssignmentSlot(g.Todo)].At) {
			blocked = append(blocked, g)
			continue
		}
		if g := signals[i]; queued[queuedSignalKey(g)] {
			continue // durable relay admission already owns this signal
		}
		if owned, err := s.outboxOwnsReviewWake(ctx, signals[i]); err != nil {
			return nil, signals, nil, err
		} else if owned {
			continue
		}
		scoped, handled := s.tasks.turns.SignalNotice(ctx, turnSaid(signals[i]), signals[i].QueuedCopy) // of its agent (#49493); sibling said is mainline #49047
		if g := signals[i]; g.Rewound.IsZero() && (handled || scoped.SiblingSaidIn(g.Kind, func(key string) (string, time.Time) { return previous[key].Hash, previous[key].At })) {
			continue
		}
		current, undelivered := pending[signals[i].ID()]
		short := "rewound|" + signals[i].Own()
		if !signals[i].Rewound.IsZero() { // the message that left the fingerprint is gone: this one leaves its key, as it has no words
			next[short] = superviseFingerprint{Hash: signals[i].Key, At: now.UTC(), Todo: signals[i].Todo}
			out, kept, outKeys = append(out, entry), append(kept, signals[i]), append(outKeys, "")
			continue
		}
		again := signals[i].Key != "" && next[short].Hash == signals[i].Key && !current.Untold // after that window, still without the words
		if again && window > 0 && now.Sub(next[short].At) < window {
			continue
		}
		key, hash := digestFingerprint(entry, signals[i])
		seen, ok := next[key]
		if g := signals[i]; g.Kind == supervisequeue.SigAllStopped {
			known, currentOwner, migrated := supervisequeue.StopKnown(next, g.Todo, g.Key, key, hash, g.Recipient, undelivered, current.Untold, readFingerprint)
			upgraded = upgraded || migrated
			if known {
				continue
			}
			ok = ok && currentOwner
		}
		if ok && signals[i].TurnScopedReport() {
			// Reuse the cutoff read with this signal's scope, not a later directive snapshot (#interleave).
			if directiveAt := scoped.Cutoff(); !directiveAt.IsZero() && signals[i].TurnTime().After(directiveAt) && !seen.At.After(directiveAt) {
				ok = false
			}
		}
		if !ok && signals[i].Kind == supervisequeue.SigReport && strings.HasPrefix(signals[i].Key, "missing-delivery-pr:") {
			legacy := signals[i]
			legacy.Key = "" // the old generic fingerprint did not include a report key
			legacyKey, legacyHash := digestFingerprint(entry, legacy)
			if old, found := next[legacyKey]; found && old.Key == "" && old.Hash == legacyHash {
				seen, ok = old, true // honor a proven pre-upgrade ACK, never an unconfirmed reservation
				seen.Hash = hash
			}
		}
		if !ok && signals[i].ExternalPRReview() && signals[i].Recipient == "" && signals[i].To != "" {
			alt := signals[i]
			alt.Recipient = alt.To
			altKey, _ := digestFingerprint(entry, alt)
			seen, ok = next[altKey]
		}
		bound := seen.Stale || seen.Todo != "" && (!seen.Routine || !policy.Enabled)
		if ok && seen.Hash == hash && !current.Untold && supervisequeue.Duplicate(signals[i].Key, current.Key, seen.Key, current.PendingPredecessors, undelivered, seen.Permanent, bound, policy.Enabled, now, seen.At, window) {
			if !seen.Permanent || seen.Key != "" {
				s.logf("supervise: signal deduplicated without delivery: todo=%s kind=%s key=%s seen_at=%s reserved_key=%q", signals[i].Todo, signals[i].Kind, signals[i].Key, seen.At.UTC().Format(time.RFC3339Nano), seen.Key)
			}
			continue
		}
		other := signals[i]
		other.Key += "'"
		otherKey, _ := digestFingerprint(entry, other)
		news := ok && seen.Hash != hash || !ok && otherKey != key // a kind that remembers each key apart was never told of this one
		onItsWay := func(q supervisequeue.Signal) bool { return !q.Rewound.IsZero() && q.SameAgent(signals[i]) }
		if again || !news && (current.Untold || slices.ContainsFunc(onWay, onItsWay)) { // the words are, or may be, those of the message that is gone
			entry, signals[i].Detail, signals[i].Rewound = entry.AfterRewind(), "", now.UTC() // also where it is written anew: in the queue, or put back
			next[short] = superviseFingerprint{Hash: signals[i].Key, At: now.UTC(), Todo: signals[i].Todo}
		} else if current.Untold { // news: nothing about it was rewound, also when it is put back or this manager ends
			signals[i].Untold = false
			s.relays.MarkReserved(context.Background(), signals[i])
		}
		id := [2]string{key, hash}
		if _, ok := b.resuming[id]; ok && delivery != digestDelivery {
			continue
		}
		if resuming {
			if slices.Contains(resumingIDs, id) {
				continue
			}
			resumingIDs = append(resumingIDs, id)
		}
		fingerprint := superviseFingerprint{Hash: hash, At: now.UTC(), Key: signals[i].Key, Permanent: signals[i].MatterWake() || signals[i].Kind == bgjob.Completed || signals[i].Kind == supervisequeue.SigReviewNudge || signals[i].Kind == supervisequeue.SigAcceptanceRecheck || signals[i].Kind == supervisequeue.SigAdmissionWait || signals[i].Kind == supervisequeue.SigParkContactDue || signals[i].Kind == supervisequeue.SigParkPRReviewDue || signals[i].Kind == supervisequeue.SigPRConflict ||
			signals[i].Kind == supervisequeue.SigDraftPR || signals[i].Kind == supervisequeue.SigParkedSummary || signals[i].Kind == supervisequeue.SigPREvent || signals[i].Kind == supervisequeue.SigPRMerged || signals[i].Kind == supervisequeue.SigNeedsUserExternalInfo,
			Routine: policy.Enabled && signals[i].StalledShell == "" && !relay.DigestAtOnce(signals[i]),
			Stale:   signals[i].Kind == supervisequeue.SigStaleTodo}
		if signals[i].Kind == supervisequeue.SigParkContactDue || signals[i].Kind == supervisequeue.SigParkPRReviewDue || signals[i].Kind == supervisequeue.SigAllStopped || signals[i].Kind == supervisequeue.SigParkedSummary || signals[i].Kind == supervisequeue.SigPREvent || signals[i].Kind == supervisequeue.SigPRMerged || signals[i].Kind == supervisequeue.SigNeedsUserExternalInfo || signals[i].Kind == supervisequeue.SigRecovered || keptUntilChange(signals[i]) || signals[i].Kind == supervisequeue.SigStaleTodo {
			fingerprint.Todo = signals[i].Todo
		}
		if g := signals[i]; g.Kind == supervisequeue.SigReviewNudge || g.Kind == supervisequeue.SigAcceptanceRecheck || g.Kind == supervisequeue.SigAdmissionWait || g.Kind == supervisequeue.SigTodoReady || g.Kind == supervisequeue.SigParentCloseout || g.Kind == supervisequeue.SigCoveredByDone || g.Kind == supervisequeue.SigOutageRecovery || g.Kind == supervisequeue.SigTopicFollowup ||
			g.TodoV2Wake() || g.ExternalPRReview() || g.Kind == supervisequeue.SigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.InboxForwardFailed() {
			fingerprint.Todo = g.Todo
		}
		if signals[i].Kind == supervisequeue.SigAllStopped {
			latest := maxTime(next[supervisequeue.ReceiptSlot(signals[i].Todo, signals[i].Recipient)].At, b.lastStopReservation)
			fingerprint.At = supervisequeue.NextReservation(now, maxTime(seen.At, next[supervisequeue.AssignmentSlot(signals[i].Todo)].At), latest)
			b.lastStopReservation = fingerprint.At
			signals[i].Generation = fingerprint.At
		}
		next[key] = fingerprint
		if g, turnKey := signals[i], scoped.SiblingKey(); turnKey != "" {
			prevInBatch, exists := batchTurn[turnKey]
			turnKind, turnAt := scoped.BatchMark(g.Kind, now, prevInBatch.Hash, prevInBatch.At, exists)
			fp := superviseFingerprint{Hash: turnKind, At: turnAt, Todo: g.Todo}
			batchTurn[turnKey], next[turnKey] = fp, fp
		}
		out, kept, outKeys = append(out, entry), append(kept, signals[i]), append(outKeys, key)
	}
	if len(dir) > 0 && dir[0] != nil && delivery == digestDelivery && len(out) > 0 && cfg.SupervisionDirectionDenoise != nil && *cfg.SupervisionDirectionDenoise &&
		supervisequeue.ResolveDirectionScope(dir[0].To(), cfg.Main, cfg.BackgroundSupervisor, dir[0].To(), true, s.supervisionRoleOf(ctx, dir[0].To()).IsLeader()) != "" {
		out, kept, _ = supervisequeue.ApplyDirectionDenoiseFor(dir[0], out, kept, outKeys, now, dirWindow, previous, next,
			func(f superviseFingerprint) string { return f.Hash }, func(f superviseFingerprint) string { return f.Key }, func(f superviseFingerprint) time.Time { return f.At },
			func(hash, token string, at time.Time) superviseFingerprint {
				return superviseFingerprint{Hash: hash, At: at, Key: token}
			},
			func(e prompts.SuperviseEntry, g supervisequeue.Signal) supervisequeue.DirectionNotice {
				t, ok := s.book().Now(g.Todo)
				return supervisequeue.DescribeDirectionNotice(supervisequeue.ResolveDirectionScope(dir[0].To(), cfg.Main, cfg.BackgroundSupervisor, t.DirectionID, ok, true), g.Todo, g.Kind, g.Report, supervisequeue.DirectionEntryContent(e, g.Detail), supervisequeue.DirectionSignalImmediate(g.Key, relay.SignalClass(g).AtOnce(), relay.DigestAtOnce(g), g.P0, g.Handoff, g.ParkWake, g.HasTodoDelivery(), g.TaskResultID != "", g.BgJob != nil, g.SupervisorFollowUp(), g.ReportedBlock(), g.DeliveryAssociationPR != "", g.StalledShell != "", ok && supervisequeue.IsDirectionHighPriority(t.Priority)), g.At, g.Key)
			}, supervisequeue.AnnotateDirectionEntry)
	}
	if len(blocked) > 0 {
		if eligible != nil {
			*eligible = supervisequeue.Excluding(*eligible, blocked, supervisequeue.Signal.Identity)
		}
		s.restoreDigest(blocked, time.Time{}, time.Time{})
	}
	if resuming {
		return out, kept, supervisequeue.ClaimResume(&b.resuming, resumingIDs), nil
	}
	if len(out) == 0 && !upgraded {
		return nil, nil, func() {}, nil
	}
	rollback, err := history.Reserve(ctx, next, s.logf)
	if err != nil {
		return nil, signals, nil, err
	}
	return out, kept, rollback, nil
}

type dedupChange struct {
	confirmed bool // delivery has happened even if the store rejects the ACK
	cached    bool // a routine pruning pass can reuse this manager's history
}

// Under dedupMu, retain confirmed sends locally even if the save fails.
func (s *Service) updateDedupLocked(ctx context.Context, operation dedupChange, change func(map[string]superviseFingerprint)) error {
	return supervisequeue.ChangeHistory(ctx, s.store(), &s.tasks.judging, superviseDedupKey, &s.supervise.dedup, operation.cached, operation.confirmed, change)
}

func (s *Service) ackSupervisionDedupLocked(ctx context.Context, signals []supervisequeue.Signal, rendered ...map[[2]string]string) {
	if len(signals) == 0 {
		return
	}
	err := s.updateDedupLocked(ctx, dedupChange{confirmed: true}, func(next map[string]superviseFingerprint) {
		supervisequeue.AckDirectionSignals(next, signals, func(g supervisequeue.Signal) string { return supervisequeue.DirectionReservationToken(g.Todo, g.Key) }, func(f superviseFingerprint) string { return f.Key }, func(f superviseFingerprint) superviseFingerprint { f.Key = ""; return f }, func(f superviseFingerprint) time.Time { return f.At })
		for _, g := range signals {
			if g.HasTodoDelivery() {
				continue
			}
			stable := g.Kind == supervisequeue.SigAllStopped || g.Kind == supervisequeue.SigStaleTodo || g.MatterWake() || g.BgJob != nil || g.Kind == supervisequeue.SigAcceptanceRecheck || g.Kind == supervisequeue.SigReport && strings.HasPrefix(g.Key, "missing-delivery-pr:") || g.TaskResultID != "" || g.Kind == supervisequeue.SigAdmissionWait || g.Kind == supervisequeue.SigAgentSendReplies || g.Kind == supervisequeue.SigPRConflict || g.Kind == supervisequeue.SigDraftPR || g.Kind == supervisequeue.SigPRMerged || g.Kind == supervisequeue.SigNeedsUserExternalInfo || g.Kind == supervisequeue.SigOutageRecovery || g.Kind == supervisequeue.SigTopicFollowup ||
				g.Kind == supervisequeue.SigTodoReady || g.TodoV2Wake() || g.Kind == supervisequeue.SigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.InboxForwardFailed() || g.Kind == supervisequeue.SigIdle && g.Handoff
			if !stable {
				// Unmarked legacy deliveries retain their established acknowledgment path.
				t, ok := s.book().Now(g.Todo)
				if !ok || !t.Supervision.Assigned() {
					continue
				}
			}
			key := ""
			if len(rendered) > 0 {
				key = rendered[0][[2]string{g.ID(), g.Key}]
			}
			if key == "" {
				if !stable {
					continue
				}
				key, _ = digestFingerprint(prompts.SuperviseEntry{}, g)
			}
			if g.Kind == supervisequeue.SigAllStopped {
				supervisequeue.Confirm(next, supervisequeue.LeaderEvent(g), g.LeaderReceipt, readFingerprint, stampStop)
				continue
			}
			if seen, ok := next[key]; ok && seen.Key != "" && seen.Key == g.Key {
				seen.Key = ""
				next[key] = seen
			}
		}
	})
	s.tasks.judging.LogErr(err, s.logf, "supervise: could not persist delivery acknowledgment: %v")
}

// Retire only the unsent stretch under dedupMu.
func (s *Service) settleStaleStops(moot []supervisequeue.Signal) []supervisequeue.Signal {
	return slices.DeleteFunc(moot, func(g supervisequeue.Signal) bool {
		if g.Kind != supervisequeue.SigAllStopped {
			return false
		}
		s.ackSupervisePending([]supervisequeue.Signal{g})
		b := &s.supervise
		b.mu.Lock()
		defer b.mu.Unlock()
		b.forgetToldLocked(g)
		return true
	})
}

// Only an untried withdrawal can release a queued reservation.
func (s *Service) forgetSupervision(ctx context.Context, signals []supervisequeue.Signal, web string) error {
	_, err := s.releaseSupervision(ctx, signals, web)
	return err
}

func (s *Service) releaseSupervision(ctx context.Context, signals []supervisequeue.Signal, web string) ([]supervisequeue.Signal, error) {
	var owned []supervisequeue.Signal
	err := s.updateDedupLocked(ctx, dedupChange{}, func(next map[string]superviseFingerprint) {
		for _, g := range signals {
			var entry prompts.SuperviseEntry
			if g.Kind != supervisequeue.SigAllStopped && !g.ExternalPRReview() && !(g.Kind == supervisequeue.SigIdle && g.Handoff) {
				lookup := g
				if lookup.Kind == supervisequeue.SigReview {
					lookup.Recipient = ""
				}
				var ok bool
				if entry, ok = s.digestEntry(ctx, lookup, web); !ok {
					owned = append(owned, g)
					continue
				}
			}
			slot, _ := digestFingerprint(entry, g)
			seen := next[slot]
			if g.Kind == supervisequeue.SigAllStopped && !ownsStop(g, seen) {
				continue
			}
			if seen.Key == g.Key {
				delete(next, slot)
			}
			owned = append(owned, g)
		}
	})
	return owned, err
}

// An obsolete idle no longer renders. Match its stored slot and generation before releasing it.
func (s *Service) forgetWithdrawnStops(ctx context.Context, stops []supervisequeue.Signal, rest ...supervisequeue.Signal) error {
	return s.updateDedupLocked(ctx, dedupChange{}, func(next map[string]superviseFingerprint) {
		all := slices.Concat(stops, rest)
		supervisequeue.ForgetTurnSiblingBatch(next, all, func(g supervisequeue.Signal) supervisequeue.TurnScoped {
			return s.tasks.turns.SignalScope(ctx, turnSaid(g)) // agent and directive cutoff as the ledger reads them (#49493)
		}, func(f superviseFingerprint) (string, time.Time) { return f.Hash, f.At })
		for i, g := range all {
			if g.Kind == supervisequeue.SigAllStopped {
				key, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
				if seen := next[key]; supervisequeue.OwnsReservation(g.Key, hash, g.Generation, seen.Key, seen.Hash, seen.At) {
					delete(next, key)
					s.supervise.mu.Lock()
					s.supervise.forgetToldLocked(g)
					s.supervise.mu.Unlock()
				}
				continue
			}
			if i < len(stops) && g.Kind != supervisequeue.SigIdle || g.Handoff || g.SupervisorFollowUp() || g.BgJob != nil || g.TaskResultID != "" {
				continue // kinds whose fingerprint is not the agent's slot
			}
			maps.DeleteFunc(next, func(key string, seen superviseFingerprint) bool {
				return supervisequeue.MatchIdleSlot(key, seen.Key, g.Key, g.Todo, g.Machine, g.Session, g.Kind, g.Report, g.To)
			})
		}
	})
}

// Prune task-bound receipts when the task closes, independently of elapsed time.
func (s *Service) pruneAllStoppedDedup(ctx context.Context) {
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	err := s.updateDedupLocked(ctx, dedupChange{cached: true}, func(next map[string]superviseFingerprint) {
		maps.DeleteFunc(next, func(key string, seen superviseFingerprint) bool {
			todo := supervisequeue.BoundTask(seen.Todo, key, seen.Permanent, supervisequeue.SigParkedSummary)
			task, ok := s.book().Resident(todo)
			return todo != "" && (!ok || task.DoneAt != nil)
		})
	})
	s.tasks.judging.LogErr(err, s.logf, "supervise: cannot prune inactivity fingerprints: %v")
}

// Reopening a task allows a new readiness transition.
func (s *Service) clearTodoReadyDedup(ctx context.Context, todoID string) {
	s.clearTaskBoundSignalDedup(ctx, todoID, supervisequeue.SigTodoReady)
}

// clearParentCloseoutDedup removes the task-bound supervisequeue.SigParentCloseout deduplication entry for todoID when reopened.
func (s *Service) clearParentCloseoutDedup(ctx context.Context, todoID string) {
	s.clearTaskBoundSignalDedup(ctx, todoID, supervisequeue.SigParentCloseout)
}

func (s *Service) clearTaskBoundSignalDedup(ctx context.Context, todoID, kind string) {
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	err := s.updateDedupLocked(ctx, dedupChange{}, func(next map[string]superviseFingerprint) {
		key, _ := digestFingerprint(prompts.SuperviseEntry{}, supervisequeue.Signal{Todo: todoID, Kind: kind})
		delete(next, key)
	})
	s.tasks.judging.LogErr(err, s.logf, "supervise: cannot clear %s deduplication entry for %s: %v", kind, todoID)
}

// An empty key targets a stale pending wake, including a row awaiting restoration. Preserve newer completions.
func (s *Service) retractSuperviseSignal(g supervisequeue.Signal) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	id := g.ID()
	cur, pending := b.pending[id]
	if g.Key == "" {
		if pending {
			if _, valid := s.agentSendReplyStillValid(cur, false); valid {
				return true
			}
			g.Key = cur.Key
		} else {
			cur, waits, ok := s.relays.ReadSignal(context.Background(), id)
			if !ok {
				s.logf("supervise: could not retract superseded %s signal", g.Kind)
				return false
			}
			if !waits {
				return true
			}
			if _, valid := s.agentSendReplyStillValid(cur, false); valid {
				return true
			}
			removed, ok := s.relays.RetractSignalIfKey(context.Background(), id, cur.Key)
			if !ok {
				s.logf("supervise: could not retract superseded %s signal", g.Kind)
				return false
			}
			if removed {
				b.forgetToldLocked(cur)
			}
			return true
		}
	}
	if pending && cur.Key == g.Key {
		delete(b.pending, id)
		clearEmptyBatchBucketLocked(b, cur.BatchTo)
	}
	b.forgetToldLocked(g)
	saved := s.relays.AckSignals(context.Background(), []supervisequeue.Signal{g})
	if !saved {
		s.logf("supervise: could not retract superseded %s signal", g.Kind)
	}
	return saved
}

// Put back each signal until backoff or turn end. Report whether a hold merits a log entry.
func (s *Service) restoreDeferred(signals []supervisequeue.Signal, now, prev time.Time, busyTo string) (notable bool) {
	signals = slices.Clone(signals)
	for i := range signals {
		g := &signals[i]
		if g.DeadlineWake() {
			g.RetryHold, g.NotBefore = g.RetryHold.DeferDeadline(now, g.NotBefore, busyTo)
		} else {
			g.RetryHold = g.RetryHold.Defer(now, time.Time{}, busyTo)
		}
		notable = notable || signals[i].RetryHold.Notable()
	}
	s.restoreDigest(signals, now, prev)
	return notable
}

func (s *Service) restoreDigest(signals []supervisequeue.Signal, at, prev time.Time) {
	mode := s.supervisionMode(context.Background())
	if mode == supervisionModeOff {
		return // withdrawn, not retried: they would otherwise come back once the switch is on again
	}
	if mode == supervisionModeOutcomes {
		signals = slices.DeleteFunc(slices.Clone(signals), func(g supervisequeue.Signal) bool { return !supervisionSignalAllowed(mode, g) })
	}
	b := &s.supervise
	b.mu.Lock()
	b.init()
	defer b.mu.Unlock()
	if b.last.Equal(at) {
		b.last = prev
	}
	now, delay := time.Now(), s.superviseTimings().urgent
	var urgent bool
	for _, g := range signals {
		if sent := b.sent[g.ID()]; sent != "" && sent != g.Key && b.taken[g.ID()] != g.Key {
			continue
		}
		b.forgetToldLocked(g)
		if _, valid := s.agentSendReplyStillValid(g, false); !valid {
			continue
		}
		var timed bool
		g.RetryHold, timed = g.RetryHold.Resume(now, delay)
		if g.Kind == supervisequeue.SigAllStopped && !timed && !g.RetryHold.Pending(now) {
			g.RetryHold, timed = g.RetryHold.Retry(now, delay), true
		}
		if cur, newer := b.pending[g.ID()]; newer {
			cur = cur.Over(g)
			switch {
			case g.Kind == supervisequeue.SigReport && cur.Key != g.Key:
				cur = supervisequeue.JoinReports(g, cur)
			case g.Kind == supervisequeue.SigInbox && cur.Key != g.Key:
				cur = supervisequeue.JoinInbox(g, cur)
			case g.Kind == supervisequeue.SigOutageRecovery:
				cur = supervisequeue.JoinOutageRecovery(g, cur)
			case g.Kind == supervisequeue.SigAllStopped && cur.Key != g.Key:
				continue // a newer observation won while the digest owned this key
			case cur.Key == g.Key:
				if cur.DeadlineWake() && g.NotBefore.After(cur.NotBefore) {
					cur.NotBefore = g.NotBefore
				}
				cur = cur.MergeWait(g)
			}
			g = cur
		}
		urgent = urgent || !timed
		s.checkpointDigestLocked(g, now)
	}
	if urgent {
		s.retryDigestLocked(delay)
	} else {
		s.scheduleDigestLocked(now)
	}
}

// A failed checkpoint blocks only its own key until its write retry.
func (s *Service) checkpointDigestLocked(g supervisequeue.Signal, now time.Time) bool {
	b := &s.supervise
	if current := b.pending[g.ID()]; g.Kind == supervisequeue.SigAllStopped && current.Key == g.Key {
		g.PendingPredecessors = current.PendingPredecessors
	}
	g.RetrySave = time.Time{}
	saved := false
	if b.pendingLoaded || g.Kind != supervisequeue.SigAllStopped {
		g, saved = s.relays.CheckpointSignal(context.Background(), g, now)
	}
	if g.IsStop() {
		if saved {
			g = s.savedStop(g)
		} else {
			g.RetrySave = time.Now().Add(s.superviseTimings().urgent)
		}
	}
	b.pending[g.ID()] = g
	return saved
}

func (s *Service) ackLeaderSourceDedup(ctx context.Context, signals []supervisequeue.Signal) {
	var sources []supervisequeue.Signal
	for _, g := range signals {
		if g.Kind == supervisequeue.SigAdmissionWait || g.Kind == supervisequeue.SigTopicFollowup || g.Kind == supervisequeue.SigAllStopped {
			g.LeaderReceipt = g.IsStop()
			sources = append(sources, g)
		}
	}
	s.ackSupervisionDedupLocked(ctx, sources)
}

func ownsStop(g supervisequeue.Signal, seen superviseFingerprint) bool {
	_, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
	return supervisequeue.OwnsReservation(g.Key, hash, g.Generation, seen.Key, seen.Hash, seen.At)
}

func signalTask(g supervisequeue.Signal) string { return g.Todo }

func (s *Service) retrySupervisionSoon() {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	s.retryDigestLocked(s.superviseTimings().urgent)
	b.mu.Unlock()
}

// Probe outside dedupMu and recheck ownership before committing.
func (s *Service) reconcileStops(parent context.Context) bool {
	fenced, unbind := s.writerLease.Bind(parent)
	defer unbind()
	ctx, cancel := context.WithTimeout(fenced, relayWriteTimeout)
	defer cancel()
	b := &s.supervise
	settled, err := supervisequeue.Reconcile(ctx, &b.dedupMu, &b.mu, &b.stopScans, s.relays.Receipts(), relay.QueuedStops,
		func(ctx context.Context, attempt supervisequeue.StopReceipt, cursor *[2]int) bool {
			machine, session, isLeader, found := attempt.Probe(ctx, parseLeaderRef, func(to string) string {
				return s.directionMachine(ctx, s.settings(ctx), to)
			}, func(probe context.Context, machine, session, id, match string, at time.Time) bool {
				msg := relay.Message{Tool: relay.SuperviseTool, From: relay.SuperviseTool, OnceID: id, TriedAt: at, ScanFrom: cursor[0], ScanThrough: cursor[1]}
				ok, err := s.scanRelayWithin(probe, machine, session, &msg, match)
				cursor[0], cursor[1] = msg.ScanFrom, msg.ScanThrough
				return err == nil && ok
			})
			return found || isLeader && supervisequeue.ReplayLeader(ctx, s.relays.Receipts(), &b.routingMu, attempt, session, supervisequeue.LeaderEvent, signalTask,
				func(list []supervisequeue.Signal) (bool, bool) {
					if !supervisionSignalsAllowed(s.supervisionMode(ctx), list) {
						return false, true
					}
					fresh, ready, retry := s.allStoppedBatch(ctx, list)
					if len(retry) > 0 {
						return false, false
					}
					for _, g := range ready {
						task, exists := s.book().Now(g.Todo)
						if !exists || task.ClosedForGood() {
							return false, true
						}
						lead, supervised, reachable := s.leaderSupervisor(task)
						if !reachable || lead.MachineID != machine || lead.SessionID != session {
							return false, !supervised || reachable
						}
						if _, valid, retry := s.digestEntryChecked(fresh, g, ""); !valid || retry {
							return false, !retry
						}
					}
					return true, true
				},
				func(params map[string]any, list []supervisequeue.Signal, out any) error {
					if list == nil {
						return supervisequeue.RetireLeader(ctx, machine, params, out, s.conversationParamsAvailable, s.callDevice)
					}
					return s.call(supervisionSourceContext(ctx, list), machine, DeviceSessionSendOnce, params, &todoNodeReceipt{})
				}, s.logf)
		}, func(records map[string]bool) supervisequeue.OpenReceipts {
			return supervisequeue.OpenLeaders(records, supervisequeue.LeaderEvent)
		},
		func(update func(map[string]superviseFingerprint)) error {
			return s.updateDedupLocked(ctx, dedupChange{}, update)
		}, readFingerprint, stampStop,
		func(todo, key string, at time.Time, deferred bool) bool {
			g := supervisequeue.Signal{Kind: supervisequeue.SigAllStopped, Todo: todo, Key: key}
			if !deferred {
				b.forgetToldLocked(g)
				return true
			}
			v, ok := s.relays.ReadSignalsWithin(ctx)
			row := v.Pending[g.ID()]
			if !ok || ctx.Err() != nil || row.Key != key || !row.Generation.Equal(at) {
				return ok
			}
			if cur := b.pending[g.ID()]; cur.Key != "" && (cur.Key != key || cur.Generation.After(at)) {
				return true
			}
			b.init()
			b.forgetToldLocked(row)
			row.QueuedCopy = false
			row.RetryHold = row.RetryHold.Retry(time.Now(), s.superviseTimings().urgent)
			b.pending[g.ID()] = row
			s.armDigestLocked(row.RetryHold.Due(row.NotBefore))
			return true
		})
	if !settled {
		s.tasks.judging.LogErr(err, s.logf, "supervise: retry stop settlement: %v")
		if ctx.Err() == nil {
			go s.retrySupervisionSoon()
		}
	}
	return settled
}

func stampStop(todo, key, hash string, at time.Time) superviseFingerprint {
	return superviseFingerprint{Todo: todo, Key: key, Hash: hash, At: at, Permanent: true}
}

func readFingerprint(f superviseFingerprint) (string, string, time.Time) { return f.Key, f.Hash, f.At }
