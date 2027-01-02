package relay

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// digestMail reads supervision's messages among the queued ones (supervisequeue.Mail).
type digestMail struct{}

func (digestMail) Ours(m Message) bool { return m.Tool == SuperviseTool }
func (digestMail) Signals(m Message) ([]supervisequeue.Signal, bool) {
	return supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals)
}
func (digestMail) Struck(m Message) bool { return m.Withdrawn }
func (digestMail) Carrying(m Message, signals []supervisequeue.Signal) Message {
	m.Signals = supervisequeue.EncodeSignals(signals)
	return m
}
func (w digestMail) Strike(m Message, replay []supervisequeue.Signal) Message {
	m.Withdrawn = true
	return w.Carrying(m, replay)
}

// ReplaceDigest puts supervision message msg in the place of the one that waits for to and carries those signals, which msg
// tells too, and reports whether one did and that is saved. Another one keeps its place: msg does not tell what it does.
func (b *Ledger) ReplaceDigest(ctx context.Context, to string, msg Message, carried string) bool {
	return b.signals().Replace(ctx, to, superseding{b, to, msg, carried})
}

// superseding is msg on its way to that place (Replacement).
type superseding struct {
	b       *Ledger
	to      string
	msg     Message
	carried string
}

// Blocked: a withdrawn, tried or doubtful supervision message still owns the outcome of its original send. A drain settles
// it before a replacement can say any of the same signals under a new message id (#5732).
func (r superseding) Blocked(m Message) bool { return r.b.unresolved(r.to, m) }

func (r superseding) Over(m Message) (Message, bool) {
	return r.msg.Replacing(m, time.Now()), m.Tool == SuperviseTool && m.Signals == r.carried // it waited since then
}

func (r superseding) Enter(pending map[string]supervisequeue.Signal) bool {
	signals, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](r.msg.Signals)
	supervisequeue.AckPending(pending, signals)
	return len(signals) > 0
}

// Tracked is msg, to go to to, with an id for the to-do deliveries it tells to be recorded under (Outbox): the one it has,
// or its own.
func (msg Message) Tracked(to string) Message {
	signals, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
	if msg.TodoDeliveryID == "" && slices.ContainsFunc(signals, supervisequeue.Signal.HasTodoDelivery) {
		msg.TodoDeliveryID = MessageID(to, msg)
	}
	return msg
}

// Backlog is the signals of a supervision message that nobody tried, for one digest to say with others; false: it is to go in
// as it is.
func (msg Message) Backlog(inDoubt bool) ([]supervisequeue.Signal, bool) {
	m := msg
	if m.Tool != SuperviseTool || m.Withdrawn || m.DecisionImageRefs != "" || !m.TriedAt.IsZero() || !m.DoubtedAt.IsZero() || m.Looks != 0 || !m.LookAfter.IsZero() || m.DeliveryQueued || !m.Due.IsZero() || inDoubt {
		return nil, false
	}
	signals, structured := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals)
	if !structured || len(signals) == 0 || slices.ContainsFunc(signals, supervisequeue.Signal.ToldAlone) {
		return nil, false
	}
	if m.TodoDeliveryID != "" && !slices.ContainsFunc(signals, supervisequeue.Signal.HasTodoDelivery) {
		return nil, false // no signal says what the delivery is of, so it cannot be recorded under another message
	}
	return signals, true
}

// DigestChange is a queued supervision message as its signals stand now: Next stays for its receiver, Moved goes to those its
// other signals have now, and Deferred is said later.
type DigestChange = digestChangeRecord

type digestChangeRecord struct {
	Original            Message
	Next                *Message // nil: nothing of it stays
	Rest                *Message // what of it waits behind Next for a round of its own; nil: nothing
	Absorbed            []Message
	Anywhere, Untouched bool // it need not be the first; it may only be split while nobody tried it
	Rewords             bool // it was tried, and Next is not what was sent
	Moved               map[string]Message
	Signals             map[string][]supervisequeue.Signal // those of each of Moved
	Deferred            []supervisequeue.Signal
	Released            []supervisequeue.Signal // stops that hold no longer
}

// Revised is what came of a change: what was moved and deferred as saved. Frozen: nothing was changed because its receiver
// may have it as it was.
type Revised = revisedRecord

type revisedRecord struct {
	Moved    map[string]Message
	Deferred []supervisequeue.Signal
	Frozen   bool
}

// ReviseDigest saves change of a message that waits for to, with what becomes of its stops, and reports whether it did. head:
// the caller is about to send it.
func (b *Ledger) ReviseDigest(ctx context.Context, to string, head bool, change DigestChange) (Revised, bool) {
	change.Deferred = supervisequeue.CloneSignals(change.Deferred)
	r := &revision{b: b, to: to, DigestChange: change}
	out := b.signals()
	if len(change.Released)+len(change.Deferred)+len(change.Moved) > 0 {
		out = b.settling(func(book map[string]bool) {
			RecordStops(book, supervisequeue.ReleaseStop, r.Released, to, r.Original, "")
			RecordStops(book, supervisequeue.DeferredStop, r.Deferred, to, r.Original, "")
			for dest := range r.Moved {
				RecordStops(book, supervisequeue.MoveStop, r.Signals[dest], to, r.Original, dest)
			}
		})
	}
	saved := out.Revise(ctx, to, head, movedRevision{r})
	return Revised{Moved: r.Moved, Deferred: supervisequeue.CloneSignals(r.Deferred), Frozen: r.frozen}, saved
}

type revision struct {
	b  *Ledger
	to string
	DigestChange
	frozen bool
}

// movedRevision is revision as its queue sees it (Revision).
type movedRevision struct{ *revision }

func (r movedRevision) Find(queue []Message) (rest []Message, at int, ok bool) {
	rest, at, ok = supervisequeue.Locate(queue, r.Original, r.Absorbed, r.Anywhere, SameValue)
	doubted := r.b.tries.InDoubt(MessageID(r.to, r.Original))
	if ok && len(r.Deferred) > 0 && doubted {
		return rest, at, false
	}
	if ok && r.Rest != nil && (doubted || r.Original.pinned()) {
		return rest, at, false // its receiver may have the whole of it
	}
	if ok && r.Untouched {
		_, ok = r.Original.Backlog(doubted)
	}
	r.frozen = ok && r.Rewords // a tried send keeps its identity while signals still belong to its receiver
	return rest, at, ok && !r.frozen
}

func (r movedRevision) Left() (Message, bool) {
	if r.Next == nil {
		return Message{}, false
	}
	return *r.Next, true
}

func (r movedRevision) Behind() (Message, bool) {
	if r.Rest == nil {
		return Message{}, false
	}
	return *r.Rest, true
}

func (r movedRevision) Moved(queues map[string][]Message, pending map[string]supervisequeue.Signal) (_ map[string]Message, ok bool) {
	moved, ok := supervisequeue.Undelivered(r.revision.Moved, r.Signals, func(to string, g supervisequeue.Signal) bool {
		return r.b.delivered.Has(to, supervisequeue.SignalKey(g.ID(), g.Key)) || waitsFor(queues[to], pending, nil, to, g)
	})
	r.revision.Moved = moved
	return moved, ok
}

// Enter leaves every deferred signal in the durable outbox: a crash after the rewrite must not lose it.
func (r movedRevision) Enter(pending map[string]supervisequeue.Signal) bool {
	next, deferred := supervisequeue.WithDeferred(pending, r.Deferred, supervisequeue.Signal.ID, supervisequeue.Signal.Over)
	maps.Copy(pending, next)
	r.Deferred = deferred
	return len(deferred) > 0
}

// MoveDigests moves the supervision messages that wait for from, and nobody tried, to the end of to's queue, in one save.
func (b *Ledger) MoveDigests(ctx context.Context, from, to string) (moved bool, err error) {
	return b.signals().Move(ctx, from, to, func(msg Message) (Message, bool) {
		msg.OnceID = "" // the delivery id includes its destination
		return msg, supervisequeue.Tells(digestMail{}, msg)
	})
}

// StartUnknownDetail is what a to-do's supervisor is told of an agent whose start nobody confirmed.
const StartUnknownDetail = "启动结果还没确认；待办会按 creation_id 补联，不要重复开 Agent" // i18n-ignore: legacy supervisor diagnostic

// LegacyStartUnknownMessage identifies only an unambiguous legacy provisional-start notice. A mixed rendered digest
// has multiple task entries and cannot be withdrawn wholesale without risking a genuine later stop.
func LegacyStartUnknownMessage(text, todoID string) bool {
	return strings.Contains(text, todoID) && strings.Contains(text, StartUnknownDetail) && strings.Count(text, "任务「") <= 1 // i18n-ignore: legacy rendered entry marker
}

// LegacyIdleMessage identifies only a one-entry pre-structured idle. A mixed legacy digest has no exact way to rebuild
// its other members, so it stays queued rather than risking an unrelated stop or a genuine later decision.
func LegacyIdleMessage(text, todoID string) bool {
	return strings.Contains(text, todoID) && strings.Contains(text, "Agent 停下了，但没做完") && strings.Count(text, "任务「") <= 1 // i18n-ignore: legacy rendered idle and entry markers
}

// pickSignals takes the signals of the tasks ids out of supervision message m: taken are those, rest what else it tells, and
// hit whether it has any of them. known are the ids of the tasks an unstructured message may name.
func pickSignals(m Message, ids map[string]bool, known []string) (taken, rest []supervisequeue.Signal, hit bool) {
	if m.Tool != SuperviseTool {
		return nil, nil, false
	}
	rest = []supervisequeue.Signal{} // an empty list has to be stored as [], not the null of older versions
	// A message that was struck with nothing to replay has an empty list; its text still names the tasks.
	if signals, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals); len(signals) > 0 {
		for _, g := range signals {
			if ids[g.Todo] {
				taken = append(taken, g)
			} else {
				rest = append(rest, g)
			}
		}
		return taken, rest, len(taken) > 0
	}
	at := m.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	unjudged := func(id string) supervisequeue.Signal {
		return supervisequeue.Signal{Todo: id, Kind: supervisequeue.SigUnjudged,
			Key: "pre-restart-" + at.UTC().Format(time.RFC3339Nano), At: at, Detail: "重启前排队的督办"} // i18n-ignore: the supervision message is the assistant's prompt
	}
	for id := range ids {
		if strings.Contains(m.Text, id) {
			taken = append(taken, unjudged(id))
		}
	}
	if len(taken) == 0 {
		return nil, rest, false
	}
	for _, id := range known {
		if id != "" && !ids[id] && strings.Contains(m.Text, id) {
			rest = append(rest, unjudged(id))
		}
	}
	return taken, rest, true
}

// pickSignal is pickSignals for the one signal g. An unstructured message goes only when it can tell of nothing else.
func pickSignal(m Message, g supervisequeue.Signal) (taken, rest []supervisequeue.Signal, hit bool) {
	if m.Tool != SuperviseTool {
		return nil, nil, false
	}
	rest = []supervisequeue.Signal{}
	signals, structured := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals)
	for _, cur := range signals {
		if cur.Todo == g.Todo && cur.Kind == g.Kind && cur.Key == g.Key {
			taken = append(taken, cur)
		} else {
			rest = append(rest, cur)
		}
	}
	if !structured && (g.Kind == supervisequeue.SigUnjudged && LegacyStartUnknownMessage(m.Text, g.Todo) || g.Kind == supervisequeue.SigIdle && LegacyIdleMessage(m.Text, g.Todo)) {
		taken = append(taken, g)
	}
	return taken, rest, len(taken) > 0
}

// dropping takes what pick finds out of the queue of to. replay changes the signals still to be said in the same save.
func (b *Ledger) dropping(ctx context.Context, to string, pick func(Message) (taken, rest []supervisequeue.Signal, hit bool), replay func(pending map[string]supervisequeue.Signal, taken, regather []supervisequeue.Signal) bool) (n int, taken, regather []supervisequeue.Signal) {
	drop := supervisequeue.NewDropped(digestMail{}, pick, replay)
	b.signals().Withdraw(ctx, to, drop)
	return drop.Taken()
}

// DropTaskSignals takes the signals of the tasks ids out of to's queue: n messages left it, which told taken, and regather
// besides, which nobody has said then. A message that is on its way, or may have arrived, is only not sent again.
func (b *Ledger) DropTaskSignals(ctx context.Context, to string, ids map[string]bool, known []string) (n int, taken, regather []supervisequeue.Signal) {
	return b.dropping(ctx, to, func(m Message) ([]supervisequeue.Signal, []supervisequeue.Signal, bool) {
		return pickSignals(m, ids, known)
	}, nil)
}

// RetractSignal takes back exactly g, from the signals still to be said and from every queue, where what else its messages
// told is to be said again; replay is that, by id. left messages left their queue before a send of them began, and open are
// on their way or may have arrived.
func (b *Ledger) RetractSignal(ctx context.Context, g supervisequeue.Signal) (left, open int, replay map[string]supervisequeue.Signal) {
	g, replay = g.Clone(), map[string]supervisequeue.Signal{}
	var targets []string
	b.signals().Read(ctx, func(queues map[string][]Message, _ map[string]supervisequeue.Signal) {
		targets = slices.Collect(maps.Keys(queues))
	})
	if len(targets) == 0 {
		b.AckSignals(ctx, []supervisequeue.Signal{g})
		return 0, 0, replay
	}
	for _, to := range targets {
		n, taken, _ := b.dropping(ctx, to, func(m Message) ([]supervisequeue.Signal, []supervisequeue.Signal, bool) { return pickSignal(m, g) },
			func(pending map[string]supervisequeue.Signal, _, regather []supervisequeue.Signal) bool {
				before, had := pending[g.ID()]
				size := len(pending)
				supervisequeue.AckPending(pending, []supervisequeue.Signal{g})
				after, ok := pending[g.ID()]
				changed := len(pending) != size || had && (!ok || !slices.Equal(before.PendingPredecessors, after.PendingPredecessors))
				for _, candidate := range regather {
					cur, exists := pending[candidate.ID()]
					if !exists {
						cur, changed = candidate, true
						pending[candidate.ID()] = cur
					}
					replay[candidate.ID()] = cur.Clone()
				}
				return changed
			})
		left, open = left+n, open+len(taken)-n // a struck message stays for the send under way (supervisequeue.Dropped)
	}
	return left, open, replay
}

// RehomeSignals takes the signals of the tasks ids out of old's queue and has them still to be said, in one save, with what
// else their messages told, and with remaining and memory, which the caller had on their way there. A newer one wins: among
// live, what the caller gathered in memory, or here. replay are the signals this is about, and changed is what live has to
// be then, by id.
func (b *Ledger) RehomeSignals(ctx context.Context, old string, ids map[string]bool, known []string, remaining, memory []supervisequeue.Signal, live map[string]supervisequeue.Signal) (replay []supervisequeue.Signal, changed map[string]supervisequeue.Signal) {
	changed = map[string]supervisequeue.Signal{}
	b.dropping(ctx, old, func(m Message) ([]supervisequeue.Signal, []supervisequeue.Signal, bool) {
		return pickSignals(m, ids, known)
	},
		func(pending map[string]supervisequeue.Signal, queued, regather []supervisequeue.Signal) (dirty bool) {
			replay = regather
			for _, list := range [][]supervisequeue.Signal{remaining, queued, memory} {
				replay = supervisequeue.MergeSignals(replay, list)
			}
			for _, g := range pending { // an earlier attempt may already have committed the replay before its supervisor write
				if ids[g.Todo] {
					replay = supervisequeue.MergeSignals(replay, []supervisequeue.Signal{g})
				}
			}
			for _, g := range replay {
				// The first load rehomes before the signals are restored in memory. A newer one here must win over an older
				// one from the queue, rather than be overwritten before that restore reads it.
				cur := newest(g, changed, live, pending).Clone()
				if was, exists := pending[g.ID()]; !exists || was.Key != cur.Key {
					dirty = true
				}
				pending[g.ID()], changed[g.ID()] = cur, cur.Clone()
			}
			return dirty
		})
	return supervisequeue.CloneSignals(replay), changed
}

// WithdrawAllSignals takes back everything supervision still has to say, or with routineOnly what is no outcome: queued
// messages and pending signals, and emptied is who lost the last message of it that way. It is called again until it is
// saved. Without routineOnly the messages to leaders that may have arrived are not sent again either.
func (b *Ledger) WithdrawAllSignals(ctx context.Context, routineOnly bool) (queued, pending int, emptied []string) {
	if routineOnly {
		w := supervisequeue.NewOutcomesOnly(digestMail{}, func(g supervisequeue.Signal) bool { return !g.Outcome() })
		b.signals().WithdrawAll(ctx, w, &b.owed)
		queued, pending = w.Taken()
		return queued, pending, w.Emptied()
	}
	w := supervisequeue.NewSwitchedOff(digestMail{})
	b.signals().WithdrawAll(ctx, w, &b.owed, func() bool {
		return supervisequeue.WithdrawLeaders(b.st.LegacyBackground, supervisequeue.LeaderEvent)
	})
	queued, pending = w.Taken()
	return queued, pending, nil
}

// Reassigned is what a change of supervisors did to the signals.
type Reassigned = reassignedRecord

type reassignedRecord struct {
	Pending map[string]supervisequeue.Signal // what is still to be said, as saved
	Moved   []supervisequeue.Signal          // those that left a queue
	Queued  []supervisequeue.Signal          // those that changed in one
	Changed []supervisequeue.Signal          // those that changed while they were still to be said
}

// ReassignSignals has the signals of untried messages go to whom they are meant for now, and saves with that what plan says
// of the stops. fresh and live, what the caller gathered in memory, are still to be said as well. meant, leaves and stale
// are asked under the lock (supervisequeue.Assignment). When the save fails nothing changed.
func (b *Ledger) ReassignSignals(ctx context.Context, fresh []supervisequeue.Signal, live map[string]supervisequeue.Signal, plan supervisequeue.Assignments,
	meant func(supervisequeue.Signal) (supervisequeue.Signal, bool), leaves func(to string, g, now supervisequeue.Signal) bool, stale func(to string, msg Message) bool) (Reassigned, error) {
	w := supervisequeue.Reassign(digestMail{}, supervisequeue.CloneSignals(fresh), live, supervisequeue.Signal.ID, supervisequeue.MergeSignals,
		func(g supervisequeue.Signal) (supervisequeue.Signal, bool) {
			now, changed := meant(g.Clone())
			return now.Clone(), changed
		}, leaves, stale)
	pending, err := b.settling(plan.Stage).Reassign(ctx, w)
	if err != nil {
		return Reassigned{}, err
	}
	moved, queued, changed := w.Changed()
	return Reassigned{Pending: pending, Moved: supervisequeue.CloneSignals(moved), Queued: supervisequeue.CloneSignals(queued), Changed: supervisequeue.CloneSignals(changed)}, nil
}
