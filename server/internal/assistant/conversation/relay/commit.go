package relay

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/reconcile/relayrows"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
)

const casAttempts = 16

func cloneState(in state) state {
	out := relayrows.CloneState(in)
	out.normalize()
	return out
}

// pinned: the message was tried or taken back, so that it keeps its place and nothing takes it over.
func (msg Message) pinned() bool {
	return !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.Withdrawn
}

// merging tells the changes of two writers to the queued messages apart (Merging).
type merging struct{}

func (merging) Key(conv string, m Message) string {
	return cmp.Or(MessageID(conv, m), string(reconcile.MarshalCanonicalJSON(m)))
}
func (merging) Clone(q []Message) []Message { return relayrows.CloneState(q) }
func (merging) Equal(a, b Message) bool     { return SameValue(a, b) }
func (merging) EqualAll(a, b []Message) bool {
	return reconcile.SettingJSONEqual(a, b)
}
func (merging) Same(a, b Message) bool { return SameHeadContent(a, b) }
func (merging) Tried(m Message) bool   { return m.pinned() }
func (merging) Tier(m Message) int     { return m.Tier() }

func mergeMap[V any](base, target, fresh map[string]V) map[string]V {
	return reconcile.MergeMapDelta(base, target, fresh, relayrows.CloneState[V], func(a, b V) bool { return reconcile.SettingJSONEqual(a, b) })
}

func mergeFanout(base, target, fresh map[string]map[string]time.Time) map[string]map[string]time.Time {
	return reconcile.MergeFanoutDelta(base, target, fresh, func(a, b time.Time) bool { return a.Equal(b) })
}

// mergeState replays only the per-key mutations from (base -> target) onto fresh and preserves active drain heads.
func mergeState(base, target, fresh state, draining map[string]bool) state {
	fresh.normalize()
	out := state{
		DeploymentFailures:  mergeMap(base.DeploymentFailures, target.DeploymentFailures, fresh.DeploymentFailures),
		CardWakes:           mergeMap(base.CardWakes, target.CardWakes, fresh.CardWakes),
		Queue:               MergeLines(base.Queue, target.Queue, fresh.Queue, merging{}, draining),
		Hops:                mergeMap(base.Hops, target.Hops, fresh.Hops),
		SupervisePending:    mergeMap(base.SupervisePending, target.SupervisePending, fresh.SupervisePending),
		LegacyBackground:    mergeMap(base.LegacyBackground, target.LegacyBackground, fresh.LegacyBackground),
		Spawned:             mergeMap(base.Spawned, target.Spawned, fresh.Spawned),
		Spoke:               mergeMap(base.Spoke, target.Spoke, fresh.Spoke),
		Later:               MergeQuiet(base.Later, target.Later, fresh.Later, merging{}),
		LaterSends:          mergeMap(base.LaterSends, target.LaterSends, fresh.LaterSends),
		Handed:              mergeMap(base.Handed, target.Handed, fresh.Handed),
		Fanout:              mergeFanout(base.Fanout, target.Fanout, fresh.Fanout),
		KeptNotes:           relayrows.MergeSliceDelta(base.KeptNotes, target.KeptNotes, fresh.KeptNotes),
		SetupNotified:       mergeMap(base.SetupNotified, target.SetupNotified, fresh.SetupNotified),
		ConsumedConclusions: mergeMap(base.ConsumedConclusions, target.ConsumedConclusions, fresh.ConsumedConclusions),
	}
	out.SupervisePending = supervisequeue.MergePendingDelta(base.SupervisePending, target.SupervisePending, fresh.SupervisePending, out.SupervisePending)
	out.normalize()
	return out
}

// merge is mergeState with the heads that are being sent now.
func (b *Ledger) merge(base, target, cur state) state {
	return mergeState(base, target, cur, b.sending.All())
}

// checkpoint writes a whole state its own way, in place of a compare-and-set of it.
type checkpoint func(candidate state, rev *int64) (saved bool, err error)

// commit saves candidate under the state's own revision when the store supports it. The state is loaded and b.mu is held.
func (b *Ledger) commit(ctx context.Context, candidate state, own checkpoint) (state, error) {
	apart := b.laterStore() != nil
	base, target := b.persisted, cloneState(candidate)
	if apart {
		base.Later, base.LaterSends, target.Later, target.LaterSends = nil, nil, nil, nil
	}
	return b.commitWith(ctx, candidate.Later, candidate.LaterSends, target, func(fresh state) state { return b.merge(base, target, fresh) }, own)
}

func (b *Ledger) commitWith(ctx context.Context, later map[string][]Message, sends map[string]Carry, initial state, onConflict func(state) state, own checkpoint) (state, error) {
	st, apart := b.store(), b.laterStore() != nil
	if st == nil {
		if apart {
			initial.Later, initial.LaterSends = later, sends
		}
		b.st = initial
		return initial, nil
	}
	if own != nil && !b.rows.Engaged() {
		saved, err := own(initial, &b.rev)
		if err != nil {
			return state{}, err
		}
		if !saved {
			return state{}, relayrows.ErrConflict
		}
		b.persisted = initial
		return initial, nil
	}
	finish := func(cur state) state {
		b.persisted = cloneState(cur)
		b.rows.SyncInFlight(&b.persisted)
		if apart {
			cur.Later, cur.LaterSends = later, sends
		}
		b.st = cur
		return cur
	}
	cas, ok := st.(reconcile.SettingCASStore)
	if b.rows.Engaged() {
		cas, ok = &b.rows, true
	}
	if !ok {
		if err := st.PutSetting(ctx, stateKey, initial); err != nil {
			b.observe(err)
			return state{}, err
		}
		b.stamp++
		return finish(initial), nil
	}
	saved, rev, err := reconcile.RunSettingCAS(ctx, cas, stateKey, casAttempts, b.rev, initial, b.observe, func(fresh state) (state, error) {
		fresh.normalize()
		fresh = relayrows.KeepInFlight(&b.rows, fresh, b.st, b.merge)
		if apart {
			fresh.Later, fresh.LaterSends = nil, nil
		}
		next := onConflict(fresh)
		if apart {
			next.Later, next.LaterSends = nil, nil
		}
		return next, nil
	}, relayrows.ErrConflict)
	if err != nil {
		return state{}, err
	}
	b.rev = rev
	return finish(saved), nil
}

// saveRows saves the rows of ids, or the whole state where conversations have none, and tries again later when that fails.
func (b *Ledger) saveRows(ids ...string) {
	bound := b.hosts.Persistence.RelayLease()
	ctx, cancel := b.writeCtx()
	defer cancel()
	err := b.rows.Unlocked(ctx, &b.mu, &b.st, &b.persisted, &b.loaded, ids...)
	switch {
	case errors.Is(err, relayrows.ErrNotReady):
		b.saveSoon()
	case err != nil:
		b.observe(err)
		b.logf("save conversation relay rows: %v", err)
		b.retrySave(bound, err)
	}
}

// saveSignal writes one stop and nothing else, so that a slow store holds up no other conversation: the lock is free while
// it is written. It fails when a newer stop has the place meanwhile.
func (b *Ledger) saveSignal(ctx context.Context, g supervisequeue.Signal) error {
	g.RetrySave = time.Time{} // a successful write consumes this process's save timer
	apply := func(st *state) bool {
		st.normalize()
		old := st.SupervisePending[g.ID()]
		if !supervisequeue.MayReplaceStop(g.Key, old.Key, old.PendingPredecessors, slices.Contains(g.PendingPredecessors, old.Key)) {
			return false
		}
		st.SupervisePending[g.ID()] = g.MergeWait(old)
		return true
	}
	ok, _, err := relayrows.CommitOrFallback(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, g.To, true, true, apply, b.merge,
		func(ctx context.Context) (bool, error) {
			snapshot := cloneState(b.st)
			if !apply(&snapshot) {
				return false, nil
			}
			_, err := b.commit(ctx, snapshot, func(candidate state, rev *int64) (bool, error) {
				var st roundbind.RoundStore
				if store := b.store(); store != nil {
					st = store
				}
				return supervisequeue.Checkpoint(ctx, &b.mu, st, stateKey, candidate, rev, &b.stamp, &b.loaded, b.saveSoon)
			})
			return err == nil && apply(&b.st), err
		}, b.observe)
	if err == nil && !ok {
		return relayrows.ErrConflict
	}
	return err
}
