package relay

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// The signals still to be said, by what is done to them. Each of these looks, changes and saves under one hold of the lock,
// and nobody else sees the table: what comes in and what goes out is a copy.

// register saves what change makes of the signals, also when that is nothing, and reports whether it is saved. When it is
// not they are as before.
func (b *Ledger) register(ctx context.Context, change func(pending map[string]supervisequeue.Signal)) bool {
	return b.signals().Register(ctx, func(pending map[string]supervisequeue.Signal) bool { change(pending); return true }) == nil
}

// QueueSignal has g still to be said, in the place of old (nil: none), of the one that waits under its id and of those
// under absorbed; the reports under held wait no longer. A stop that may not replace the one that waits is stale, and
// changes nothing: verified is the key of a stop that g was checked against. queued is g with what it takes over.
func (b *Ledger) QueueSignal(ctx context.Context, g supervisequeue.Signal, old *supervisequeue.Signal, held, absorbed []string, verified string) (queued supervisequeue.Signal, stale, saved bool) {
	g = g.Clone()
	saved = b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		cur := pending[g.ID()]
		if stale = g.IsStop() && !supervisequeue.MayReplaceStop(g.Key, cur.Key, cur.PendingPredecessors, verified == cur.Key); stale {
			return
		}
		for _, id := range held {
			if cur, ok := pending[id]; ok {
				cur.NotBefore = time.Time{}
				pending[id] = cur
			}
		}
		// A digest may have taken the older stretch out of memory. Its entry stays here until it is delivered or in a queue,
		// so it is the reliable evidence that this different key replaces one nobody was told of.
		if cur, ok := pending[g.ID()]; ok {
			g = g.Over(cur).MergeWait(cur)
			if !g.IsStop() {
				g.PendingPredecessors = supervisequeue.RecordPredecessors(g.Key, nil, cur.Key, cur.PendingPredecessors)
			}
		}
		if old != nil {
			if cur, ok := pending[old.ID()]; ok && cur.Key == old.Key {
				delete(pending, old.ID())
			}
		}
		for _, id := range absorbed {
			delete(pending, id)
		}
		pending[g.ID()] = g
	})
	return g.Clone(), stale, saved
}

// CheckpointSignal has g, which a digest puts back at now, still to be said. A stop gives way to one it may not replace,
// which is then kept.
func (b *Ledger) CheckpointSignal(ctx context.Context, g supervisequeue.Signal, now time.Time) (kept supervisequeue.Signal, saved bool) {
	g = g.Clone()
	saved = b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		cur := pending[g.ID()]
		if g.IsStop() && cur.Key != "" {
			if !supervisequeue.MayReplaceStop(g.Key, cur.Key, cur.PendingPredecessors, slices.Contains(g.PendingPredecessors, cur.Key)) {
				g = cur
				return
			}
			cur.RetryHold = cur.RetryHold.Take(now)
			g = g.MergeWait(cur)
		}
		pending[g.ID()] = g
	})
	return g.Clone(), saved
}

// AckSignals takes off exactly the stretches in list. A newer one under the same id stays.
func (b *Ledger) AckSignals(ctx context.Context, list []supervisequeue.Signal) bool {
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) { supervisequeue.AckPending(pending, list) })
}

// ReplaceSignal puts next in the place of old, unless that is another stretch by now.
func (b *Ledger) ReplaceSignal(ctx context.Context, old, next supervisequeue.Signal) bool {
	next = next.Clone()
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		if cur, ok := pending[old.ID()]; ok && cur.Key == old.Key {
			delete(pending, old.ID())
			pending[next.ID()] = next
		}
	})
}

// ReplaceCurrent has each of current, by the key it is kept under, in the place of the same stretch.
func (b *Ledger) ReplaceCurrent(ctx context.Context, current map[string]supervisequeue.Signal) bool {
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		for id, g := range current {
			if cur, ok := pending[id]; ok && cur.Key == g.Key {
				pending[id] = g.Clone()
			}
		}
	})
}

// MarkReserved: g is about to be told, and nothing about it was rewound any more.
func (b *Ledger) MarkReserved(ctx context.Context, g supervisequeue.Signal) bool {
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		if cur, ok := pending[g.ID()]; ok && cur.Key == g.Key {
			cur.Untold = false
			pending[g.ID()] = cur
		}
	})
}

// RegatherLost has list still to be said, but for those a newer one under the same id waits for.
func (b *Ledger) RegatherLost(ctx context.Context, list []supervisequeue.Signal) bool {
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		for _, g := range list {
			supervisequeue.KeepNewer(pending, g.Clone())
		}
	})
}

// RegatherDropped has the signals in list, which left a queue with others, still to be said, unless a newer one is: among
// live, what the caller gathered in memory, or here. changed is what live has to be then, by id.
func (b *Ledger) RegatherDropped(ctx context.Context, list []supervisequeue.Signal, live map[string]supervisequeue.Signal) (changed map[string]supervisequeue.Signal) {
	changed = map[string]supervisequeue.Signal{}
	b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		for _, g := range list {
			cur := newest(g, changed, live, pending).Over(g).Clone()
			pending[g.ID()], changed[g.ID()] = cur, cur.Clone()
		}
	})
	return changed
}

// newest is what the first of books has under the id of g, or g.
func newest(g supervisequeue.Signal, books ...map[string]supervisequeue.Signal) supervisequeue.Signal {
	for _, book := range books {
		if cur, ok := book[g.ID()]; ok {
			return cur
		}
	}
	return g
}

// HoldReports has the signals under ids wait until then, those that would go earlier.
func (b *Ledger) HoldReports(ctx context.Context, ids []string, until time.Time) bool {
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		for _, id := range ids {
			if cur, ok := pending[id]; ok && cur.NotBefore.Before(until) {
				cur.NotBefore = until
				pending[id] = cur
			}
		}
	})
}

// DropDoneReport takes off the report that todoID is done.
func (b *Ledger) DropDoneReport(ctx context.Context, todoID string) bool {
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		maps.DeleteFunc(pending, func(_ string, g supervisequeue.Signal) bool { return g.Todo == todoID && g.DoneReport() })
	})
}

// RemoveTodoSignals takes off everything about todoIDs, and has regather still to be said.
func (b *Ledger) RemoveTodoSignals(ctx context.Context, todoIDs map[string]bool, regather []supervisequeue.Signal) bool {
	return b.register(ctx, func(pending map[string]supervisequeue.Signal) {
		maps.DeleteFunc(pending, func(_ string, g supervisequeue.Signal) bool { return todoIDs[g.Todo] })
		for _, g := range regather {
			pending[g.ID()] = g.Clone()
		}
	})
}

// DropSignalIDs takes off the signals kept in the slots ids, or under an id that begins with prefix. They are gone in this
// process also when the save fails, which is saved later.
func (b *Ledger) DropSignalIDs(ctx context.Context, ids []string, prefix string) {
	b.signals().Settle(ctx, func(pending map[string]supervisequeue.Signal) bool {
		before := len(pending)
		maps.DeleteFunc(pending, func(id string, _ supervisequeue.Signal) bool {
			return supervisequeue.MatchesAnyPendingSlot(id, ids) || prefix != "" && strings.HasPrefix(id, prefix)
		})
		return len(pending) != before
	})
}

// ReadSignal returns a deep copy of the signal waiting under id, if any. ok false: the state could not be read.
func (b *Ledger) ReadSignal(ctx context.Context, id string) (sig supervisequeue.Signal, waits, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return supervisequeue.Signal{}, false, false
	}
	cur, waits := b.st.SupervisePending[id]
	if !waits {
		return supervisequeue.Signal{}, false, true
	}
	return cur.Clone(), true, true
}

// RetractSignalIfKey takes off the signal waiting under id if it still has key. removed is false when nothing waited there
// or a newer key took its place. ok false: the state could not be read or saved.
func (b *Ledger) RetractSignalIfKey(ctx context.Context, id, key string) (removed, ok bool) {
	err := b.signals().Register(ctx, func(pending map[string]supervisequeue.Signal) bool {
		nowCur, waits := pending[id]
		if !waits || nowCur.Key != key {
			return false
		}
		supervisequeue.AckPending(pending, []supervisequeue.Signal{nowCur})
		removed = true
		return true
	})
	if err != nil {
		return false, false
	}
	return removed, true
}

// ReplyUpdate describes one compare-and-set change to a pending reply wake.
type ReplyUpdate = replyUpdateRecord

type replyUpdateRecord struct {
	ID          string
	ExpectedKey string
	Next        supervisequeue.Signal
	Drop        bool
}

// ReadPendingReplies returns deep copies of the pending agent_send_replies signals for self. ok false: the state could
// not be read.
func (b *Ledger) ReadPendingReplies(ctx context.Context, self string) (map[string]supervisequeue.Signal, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return nil, false
	}
	out := map[string]supervisequeue.Signal{}
	for id, cur := range b.st.SupervisePending {
		if cur.Kind == supervisequeue.SigAgentSendReplies && cur.To == self {
			out[id] = cur.Clone()
		}
	}
	return out, true
}

// ApplyReplyUpdates applies each update whose entry for self still waits with ExpectedKey, in one save. When a save fails
// nothing changes and applied is nil. conflict reports that at least one entry changed key (or kind/owner) before the lock
// was taken and was left untouched.
func (b *Ledger) ApplyReplyUpdates(ctx context.Context, self string, updates []ReplyUpdate) (applied []supervisequeue.Signal, conflict bool, err error) {
	if len(updates) == 0 {
		return nil, false, nil
	}
	err = b.signals().Register(ctx, func(pending map[string]supervisequeue.Signal) (dirty bool) {
		for _, u := range updates {
			cur, waits := pending[u.ID]
			if !waits {
				continue
			}
			if cur.Kind != supervisequeue.SigAgentSendReplies || cur.To != self || cur.Key != u.ExpectedKey {
				conflict = true
				continue
			}
			applied = append(applied, cur.Clone())
			if u.Drop {
				delete(pending, u.ID)
			} else {
				pending[u.ID] = u.Next.Clone()
			}
			dirty = true
		}
		return dirty
	})
	if err != nil {
		return nil, false, err
	}
	return applied, conflict, nil
}

// RetractReplies takes off what self (empty: anybody) is still to be told of replies to what was sent for todoID. removed is
// what that was, also when it could not be saved.
func (b *Ledger) RetractReplies(ctx context.Context, self, todoID string) (removed []supervisequeue.Signal, err error) {
	err = b.signals().Register(ctx, func(pending map[string]supervisequeue.Signal) bool {
		maps.DeleteFunc(pending, func(id string, g supervisequeue.Signal) bool {
			taken := g.MatchesReply(id, self, todoID)
			if taken {
				removed = append(removed, g)
			}
			return taken
		})
		return len(removed) > 0
	})
	return removed, err
}

// SettleSignals takes off the signals in list, which were told or are not to be told any more, and saves with that what
// became of the stops among them. saved is what is still to be said then, nil when that failed and nothing changed.
func (b *Ledger) SettleSignals(ctx context.Context, list []supervisequeue.Signal) (saved map[string]supervisequeue.Signal, err error) {
	err = b.settling(func(book map[string]bool) {
		for _, g := range list {
			if g.LeaderReceipt {
				RecordStops(book, supervisequeue.LeaderStop, []supervisequeue.Signal{g}, g.To, Message{OnceID: g.LeaderAttempt, At: g.Generation}, "")
			} else if g.DeliveredID != "" {
				RecordStops(book, supervisequeue.DeliveredStop, []supervisequeue.Signal{g}, g.To, Message{OnceID: g.DeliveredID}, "")
			}
		}
	}).Commit(ctx, func(p map[string]supervisequeue.Signal) { supervisequeue.AckPending(p, list) },
		func(p map[string]supervisequeue.Signal) { saved = p })
	return saved, err
}

// SaveStop writes stop g at once and nothing else. The lock is free while it is written, so that a slow store holds up no
// other conversation.
func (b *Ledger) SaveStop(ctx context.Context, g supervisequeue.Signal) (err error) {
	err = ErrUnreadable
	b.signals().Read(ctx, func(map[string][]Message, map[string]supervisequeue.Signal) { err = b.saveSignal(ctx, g.Clone()) })
	return err
}

// Restored is what a restart finds of supervision's signals.
type Restored = restoredRecord

type restoredRecord struct {
	Queued  []supervisequeue.Signal // those in a queued message, but for the stops
	Pending map[string]supervisequeue.Signal
	Rekeyed map[string]string // the keys of reply waits that got another one, by the old one
}

// RestoreSignals puts the signals in order after a restart: those a queue holds are not said again, and all get the names of
// today, their computers from machines, by the old name. An older version could stop between its write of the queue and that
// of the signals, which leaves both. retireMerged hears under the lock of each reply wait that became one with another. ok
// false: nothing could be read.
func (b *Ledger) RestoreSignals(ctx context.Context, machines map[string]string, retireMerged func(other, merged agentwait.ReplyNotice)) (r Restored, ok bool) {
	rename := func(g supervisequeue.Signal) (supervisequeue.Signal, bool) {
		name, known := machines[g.Machine]
		if !known || name == g.Machine {
			return g, false
		}
		g.Machine = name
		return g, true
	}
	ok = b.signals().Restore(ctx, func(queues map[string][]Message, pending map[string]supervisequeue.Signal) bool {
		// A stop needs the assignment history, which is not loaded yet: until then even the same key may name an earlier
		// owner.
		for _, signals := range digests(queues) {
			r.Queued = append(r.Queued, slices.DeleteFunc(signals, supervisequeue.Signal.IsStop)...)
		}
		for i := range r.Queued {
			r.Queued[i], _ = rename(r.Queued[i])
		}
		r.Rekeyed = agentwait.MigrateLegacyReplyWakeIDs(pending, func(g supervisequeue.Signal) (string, string, string) {
			return g.ID(), g.Key, g.AgentSendReplyWake.String()
		}, func(legacy, canonical supervisequeue.Signal) supervisequeue.Signal {
			merged, both := canonical.MergeReplyPolicy(legacy)
			if both {
				retireMerged(legacy.Clone().ReplyNotice(), merged.Clone().ReplyNotice())
			}
			return merged
		})
		moved := supervisequeue.MigratePendingSlots(pending, rename, supervisequeue.Signal.ID, func(oldID, newID string, g supervisequeue.Signal) bool {
			return supervisequeue.ShouldMigratePendingSlot(oldID, newID, g.Kind, g.Key, g.DeliveryAssociationPR, g.DecisionHandback())
		}, func(existing, incoming supervisequeue.Signal) supervisequeue.Signal {
			return supervisequeue.MergeMigratedSlot(existing, incoming, func(g supervisequeue.Signal) time.Time { return g.At }, func(g supervisequeue.Signal, at time.Time) supervisequeue.Signal { g.At = at; return g }, supervisequeue.MergeTwoSignals)
		})
		before := len(pending)
		supervisequeue.AckPending(pending, r.Queued)
		r.Pending = maps.Clone(pending)
		for id, g := range r.Pending {
			r.Pending[id] = g.Clone()
		}
		return len(r.Rekeyed) > 0 || len(pending) != before || moved
	})
	return r, ok
}
