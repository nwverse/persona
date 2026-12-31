package relay

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify/deploymentwake"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/reconcile/relayrows"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
)

// Enqueue puts msg last in to's queue, or into a wake for the same reason that waits there, and returns how many wait. A
// supervision message and a conversation_send have to be saved: 0 when they are not. Any other is kept in memory then and
// saved later.
func (b *Ledger) Enqueue(to string, msg Message) int {
	verify := msg.Tool == "conversation_send"
	n, _ := b.admit(to, msg, msg.Tool == SuperviseTool || verify, verify)
	return n
}

// EnqueueDurable is Enqueue for a caller that has msg only once: it is saved, or not queued and that is said.
func (b *Ledger) EnqueueDurable(to string, msg Message) (int, error) {
	return b.admit(to, msg, true, false)
}

func (b *Ledger) admit(to string, msg Message, durable, verifyWrite bool) (int, error) {
	at := receiver{b: b, to: to, now: time.Now().UTC()}
	e := entry{receiver: at, msg: msg}
	s := &stock{receiver: at, from: msg.From, tool: msg.Tool}
	if verifyWrite {
		var candidate Message // shared by the entry and the stock for this call only
		e.candidate, s.candidate = &candidate, &candidate
	}
	return Enqueue(context.Background(), NewReceiver(&b.mu, at), s, e, durable)
}

// EnqueueOnce puts msg last in to's queue unless it waits there. saved: the queue that holds it is saved; when it is not,
// the queue is as before.
func (b *Ledger) EnqueueOnce(to string, msg Message) (saved, added bool) {
	return NewReceiver(&b.mu, receiver{b: b, to: to, now: time.Now().UTC()}).EnqueueOnce(context.Background(), msg)
}

// EnqueueDeployment queues msg about a failed deployment once a day for each key, in one save with that key.
func (b *Ledger) EnqueueDeployment(ctx context.Context, to, key string, msg Message) (bool, error) {
	return EnqueueNoted(ctx, NewReceiver(&b.mu, receiver{b: b, to: to, now: msg.At}), record[time.Time]{field: &b.st.DeploymentFailures},
		func(seen map[string]time.Time, _ []Message) (next map[string]time.Time, _ Message, enqueue, ok bool) {
			next, msg.OnceID, ok = deploymentwake.Admit(seen, key, msg.At)
			return next, msg, true, ok
		})
}

// EnqueueCancellation has the head of target's queue, original, stay as stopped, and notice wait for the conversation that
// sent it, in one save. false: neither happened, or the head is another one by now.
func (b *Ledger) EnqueueCancellation(ctx context.Context, target string, original, stopped, notice Message) bool {
	r := NewReceiver(&b.mu, receiver{b: b, to: original.From, now: notice.At})
	return EnqueueWithStoppedHead(ctx, r, queues{b}, target, func(m Message) bool { return SameValue(m, original) }, stopped, notice)
}

// entry is msg on its way into the queue (Entry): a wake for the same reason as one that waits joins it, and the signals of
// a supervision message are no longer pending.
type entry struct {
	receiver
	msg       Message
	candidate *Message
}

func (e entry) Message() Message {
	if e.msg.Tool == SuperviseTool && e.msg.DoubtedAt.IsZero() {
		e.msg.DoubtedAt, _ = e.b.tries.Doubted(e.ID(e.msg)) // a direct send became doubtful before it was queued
	}
	return e.msg
}

func (e entry) Join(queue []Message, inc Message, sending bool) (int, Message, bool) {
	at, _, ok := reconcile.CoalesceWakeIndex(queue, inc, sending, func(m Message) reconcile.WakeMeta {
		return m.WakeMeta(e.b.tries.InDoubt(e.ID(m)))
	})
	if !ok {
		return at, inc, false
	}
	cur := queue[at]
	cur.OnceID = cmp.Or(cur.OnceID, e.ID(cur))
	cur.QueuedAt, cur.Depth, cur.Urgent, cur.DecisionAt, cur.At = reconcile.CoalescedTiming(cur.QueuedAt, inc.QueuedAt, cur.At, inc.At, cur.DecisionAt, inc.DecisionAt, e.now, cur.Depth, inc.Depth, cur.Urgent, inc.Urgent)
	if oldSigs, okOld := cur.signals(); okOld && cur.Tool == SuperviseTool && inc.Tool == SuperviseTool {
		if newSigs, okNew := inc.signals(); okNew {
			merged, _ := supervisequeue.CompactSignals(append(slices.Clone(oldSigs), newSigs...), supervisequeue.Signal.Meta, supervisequeue.MergeTwoSignals)
			cur.Signals = supervisequeue.EncodeSignals(merged)
		}
	}
	cur.Text, cur.FromTitle, cur.Title, cur.WakeReason = cmp.Or(inc.Text, cur.Text), cmp.Or(inc.FromTitle, cur.FromTitle), cmp.Or(inc.Title, cur.Title), cmp.Or(cur.WakeReason, inc.WakeReason)
	cur.CoalescedCount += 1 + inc.CoalescedCount
	return at, cur, true
}

func (e entry) Apart(queue []Message, inc Message) Message {
	if id := e.ID(inc); inc.OnceID == "" && slices.ContainsFunc(queue, func(m Message) bool { return e.ID(m) == id }) {
		inc.OnceID = fmt.Sprintf("%s-%d-%d", id, e.now.UnixNano(), len(queue))
	}
	if e.candidate != nil {
		*e.candidate = inc // the value actually stored after this round's separation; overwritten on every retry
	}
	return inc
}

func (e entry) Admitted(st *state, msg Message) {
	if signals, structured := msg.signals(); msg.Tool == SuperviseTool && structured {
		supervisequeue.AckPending(st.SupervisePending, signals)
	}
}

// stock stores the state for a message that tool of from puts into the queue (Stock), with the wakes counted in fanout.
// bound is the writer lease the write runs under, read under the lock: one bound while the caller waited for the lock must
// not keep a failed write from being tried again.
type stock struct {
	receiver
	from, tool string
	bound      *db.ManagerWriterLease
	candidate  *Message
}

func (r *stock) LinesIn(st *state) *Lines[Message] { return &st.Queue }

func (r *stock) paced(change func(*state)) func(*state) {
	return func(st *state) {
		supervisequeue.Left(r.b.held(st), r.to, st.Queue.of(r.to), r.b.sender(r.to), false) // however the earlier ones left
		change(st)
	}
}

func (r *stock) whole(change func(*state)) func(*state) {
	return func(st *state) {
		r.paced(change)(st)
		st.Fanout = mergeFanout(r.b.persisted.Fanout, r.b.fanout.Snapshot(r.now), st.Fanout)
	}
}

func (r *stock) Keep(change func(*state), why error) {
	r.whole(change)(&r.b.st)
	r.retry(why)
}

func (r *stock) retry(why error) {
	r.b.observe(why)
	r.b.retrySave(r.bound, why)
}

func (r *stock) Admit(change func(*state), must bool) error {
	b, applyWhole := r.b, r.whole(change)
	r.bound = b.hosts.Persistence.RelayLease()
	ctx, cancel := b.writeCtx()
	defer cancel()
	committed, usedFallback, err := relayrows.RunAdmit(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, r.to, r.tool == SuperviseTool, must,
		func(st *state) bool {
			r.paced(change)(st)
			if r.tool == "conversation_send" && r.from == r.to {
				relayrows.SyncSenderFanout(&st.Fanout, b.persisted.Fanout, r.to, b.fanout.SenderWindow(r.to, r.now))
			}
			return true
		}, b.merge,
		func(ctx context.Context) error {
			base, before := b.persisted, b.st
			if b.laterStore() != nil {
				base.Later, base.LaterSends, before.Later, before.LaterSends = nil, nil, nil, nil
			}
			initial := cloneState(before)
			applyWhole(&initial)
			_, err := b.commitWith(ctx, b.st.Later, b.st.LaterSends, initial, func(fresh state) state {
				if !relayrows.StatesEqual(&base, &before) {
					fresh = b.merge(base, before, fresh)
				}
				applyWhole(&fresh)
				return fresh
			}, nil)
			if err == nil {
				b.retry.Clear()
			}
			return err
		},
		func(fallback bool, err error) {
			if !fallback {
				b.observe(err)
			}
			b.logf("save conversation relay: %v", err)
		}, r.retry)
	if err != nil && r.candidate != nil && must && relayrows.IsUncertainWriteError(err) {
		// The write may have committed although its receipt was lost. Reload the current target queue under the
		// relay lock and accept only when this call's candidate is provably there unchanged. A reload failure, an
		// absent candidate or a replaced one keeps the original failure and zero waiting count.
		b.loaded = false
		readCtx, cancelRead := b.writeCtx()
		if b.load(readCtx) && r.confirmAdmission(b.st.Queue.of(r.to)) {
			committed, err = true, nil
		}
		cancelRead()
	}
	if committed && !usedFallback && r.tool == "conversation_send" && r.from != "" && r.from != r.to {
		relayrows.SyncSenderFanout(&b.st.Fanout, b.persisted.Fanout, r.from, b.fanout.SenderWindow(r.from, r.now))
		b.saveRows(r.from)
	}
	return err
}

// confirmAdmission reports whether queue holds this call's candidate under its delivery id with the same content.
func (r *stock) confirmAdmission(queue []Message) bool {
	if r.candidate == nil {
		return false
	}
	want := *r.candidate
	id := r.ID(want)
	return slices.ContainsFunc(queue, func(got Message) bool { return r.ID(got) == id && SameHeadContent(got, want) })
}

func (r *stock) Retire(change func(*state) bool, whole func()) (bool, error) {
	b := r.b
	r.bound = b.hosts.Persistence.RelayLease()
	ctx, cancel := b.writeCtx()
	defer cancel()
	return relayrows.RetireOrFallback(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, r.to, r.tool == SuperviseTool, change,
		func(base, target, cur state) state { return mergeState(base, target, cur, nil) }, whole, b.save,
		func(err error) { b.observe(err); b.logf("save conversation relay rows: %v", err) }, r.retry)
}

// signals are the supervision signals msg carries; false: it was queued before messages carried them.
func (msg Message) signals() ([]supervisequeue.Signal, bool) {
	return supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
}
