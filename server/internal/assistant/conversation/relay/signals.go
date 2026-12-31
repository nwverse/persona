package relay

import (
	"context"
	"iter"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// SignalView is what supervision still has to say and the queues its messages wait in, as they were when it was read. It
// is a copy: what its reader does with it changes nothing.
type SignalView = signalViewRecord

type signalViewRecord struct {
	Queues  map[string][]Message
	Pending map[string]supervisequeue.Signal // by the key each is kept under, which may be one of an older version

	told      map[string]bool
	sending   map[string]bool
	reserved  map[string]bool
	doubted   map[string]bool                 // delivery ids of messages nobody knows of whether they arrived
	delivered map[string]map[string]time.Time // also for a conversation nothing waits for any more
	owners    map[string]time.Time
}

// ReadSignals is that view; ok false: the state cannot be read, which is not to say that nothing waits.
func (b *Ledger) ReadSignals(ctx context.Context) (v SignalView, ok bool) {
	ok = b.signals().Read(ctx, func(queues map[string][]Message, pending map[string]supervisequeue.Signal) {
		v = b.view(queues, pending)
	})
	return v, ok
}

// ReadSignalsWithin is ReadSignals for a caller that rather comes back than waits for the lock.
func (b *Ledger) ReadSignalsWithin(ctx context.Context) (v SignalView, ok bool) {
	ok = b.signals().ReadWithin(ctx, func(queues map[string][]Message, pending map[string]supervisequeue.Signal) {
		v = b.view(queues, pending)
	})
	return v, ok
}

func (b *Ledger) view(queues map[string][]Message, pending map[string]supervisequeue.Signal) SignalView {
	v := SignalView{Queues: queues, Pending: pending, told: maps.Clone(b.st.LegacyBackground), sending: b.sending.All(),
		reserved: map[string]bool{}, doubted: map[string]bool{}, delivered: b.delivered.Snapshot(), owners: map[string]time.Time{}}
	for to, queue := range queues {
		if b.reserved(to) {
			v.reserved[to] = true
		}
		for _, m := range queue {
			if id := MessageID(to, m); b.tries.InDoubt(id) {
				v.doubted[id] = true
			}
		}
	}
	for id, turn := range b.ownerTurns {
		v.owners[id] = turn.at
	}
	return v
}

// Sending reports whether the first message of to's queue was being sent; Held also whether the queue was being moved.
func (v SignalView) Sending(to string) bool { return v.sending[to] }
func (v SignalView) Held(to string) bool    { return v.sending[to] || v.reserved[to] }

// InDoubt reports whether nobody knew if a try of m, which waits for to, arrived.
func (v SignalView) InDoubt(to string, m Message) bool { return v.doubted[MessageID(to, m)] }

// OwnerAt is since when the owner is on a round in to, zero: they are not.
func (v SignalView) OwnerAt(to string) time.Time { return v.owners[to] }

// Open are the stops whose delivery is not settled.
func (v SignalView) Open() supervisequeue.OpenReceipts {
	return supervisequeue.OpenLeaders(v.told, supervisequeue.LeaderEvent)
}

// QueuedDigest is a supervision message that waits for To.
type QueuedDigest = queuedDigestRecord

type queuedDigestRecord struct {
	Message
	To string
}

// Digests yields the supervision messages in the queues with their signals, also ones on their way.
func (v SignalView) Digests() iter.Seq2[QueuedDigest, []supervisequeue.Signal] {
	return digests(v.Queues)
}

func digests(queues map[string][]Message) iter.Seq2[QueuedDigest, []supervisequeue.Signal] {
	return func(yield func(QueuedDigest, []supervisequeue.Signal) bool) {
		for to, queue := range queues {
			for _, msg := range queue {
				if signals, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals); msg.Tool == SuperviseTool && !yield(QueuedDigest{msg, to}, signals) {
					return
				}
			}
		}
	}
}

// Stops are the stops the queued messages tell of.
func (v SignalView) Stops() supervisequeue.StopSnapshot { return QueuedStops(v.Queues) }

// QueuedStops are the stops the messages in queues tell of.
func QueuedStops(queues map[string][]Message) (snapshot supervisequeue.StopSnapshot) {
	for msg, list := range digests(queues) {
		for _, g := range list {
			snapshot.Queued(supervisequeue.LeaderEvent(g), msg.To, msg.Withdrawn, msg.At, msg.TriedAt, msg.DoubtedAt)
		}
	}
	return snapshot
}

// Told reports whether to had g already when the view was read, or has it waiting, also among live, which nobody saved yet.
func (v SignalView) Told(to string, g supervisequeue.Signal, live map[string]supervisequeue.Signal) bool {
	_, had := v.delivered[to][supervisequeue.SignalKey(g.ID(), g.Key)]
	return had || waitsFor(v.Queues[to], v.Pending, live, to, g)
}

// waitsFor reports whether g waits for to in its queue q, or among pending or live.
func waitsFor(q []Message, pending, live map[string]supervisequeue.Signal, to string, g supervisequeue.Signal) bool {
	return supervisequeue.QueueHasSignal(q, pending, live, to, g.ID(), g.Key,
		func(s supervisequeue.Signal) string { return s.Key },
		func(s supervisequeue.Signal, dst string) bool { return s.To == dst || s.Recipient == dst },
		func(m Message) ([]supervisequeue.Signal, bool) {
			if m.Tool != SuperviseTool || m.Withdrawn {
				return nil, false
			}
			return supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals)
		},
		func(s supervisequeue.Signal) string { return s.ID() },
	)
}

func signalKeys(raw string) []string {
	return supervisequeue.SignalKeys(raw, func(g supervisequeue.Signal) string { return supervisequeue.SignalKey(g.ID(), g.Key) })
}

// RecordStops notes in book that the stops among list, which msg took to to, are settled as action says.
func RecordStops(book map[string]bool, action string, list []supervisequeue.Signal, to string, msg Message, target string) {
	supervisequeue.RecordBatch(book, action, list, supervisequeue.LeaderEvent, to, MessageID(to, msg), target, msg.At, msg.TriedAt, msg.DoubtedAt)
}

func (b *Ledger) signals() Outbox[Message, supervisequeue.Signal] {
	return NewOutbox[Message, supervisequeue.Signal](&b.mu, queues{b}, &b.tries, record[supervisequeue.Signal]{&b.st.SupervisePending, supervisequeue.Signal.Clone})
}

func (b *Ledger) leaders() Outbox[Message, bool] {
	return NewOutbox[Message, bool](&b.mu, queues{b}, &b.tries, record[bool]{field: &b.st.LegacyBackground})
}

// settling is signals whose every save also takes what stage notes in the book of stops.
func (b *Ledger) settling(stage func(book map[string]bool)) Outbox[Message, supervisequeue.Signal] {
	return withRecord(b.signals(), Record[bool](record[bool]{field: &b.st.LegacyBackground}), stage)
}

// Receipts is the book of the stops and leader messages whose delivery is not settled, for supervisequeue. Whoever holds it
// can do no more to the book than these say.
type Receipts struct{ out Outbox[Message, bool] }

func (b *Ledger) Receipts() Receipts { return Receipts{b.leaders()} }

func (l Receipts) ReadWithin(ctx context.Context) (queues map[string][]Message, entries map[string]bool, ok bool) {
	ok = l.out.ReadWithin(ctx, func(q map[string][]Message, e map[string]bool) { queues, entries = q, e })
	return queues, entries, ok
}

func (l Receipts) RetireWithin(ctx context.Context, tokens []string) error {
	return l.out.RegisterWithin(ctx, func(entries map[string]bool) bool {
		for _, token := range tokens {
			delete(entries, token)
		}
		return true
	})
}

func (l Receipts) Begin(ctx context.Context, a supervisequeue.LeaderAttempt) error {
	return l.out.Register(ctx, func(entries map[string]bool) bool { maps.Copy(entries, a); return true })
}

func (l Receipts) Retire(ctx context.Context, a supervisequeue.LeaderAttempt) error {
	return l.out.Register(ctx, func(entries map[string]bool) bool { return a.Leave(entries, false, "") })
}

func (l Receipts) Settle(ctx context.Context, a supervisequeue.LeaderAttempt, doubted bool, members string) {
	l.out.Settle(ctx, func(entries map[string]bool) bool { return a.Leave(entries, doubted, members) })
}

// LegacyEvidence reports whether an old background supervisor conversation was told of a to-do.
func (b *Ledger) LegacyEvidence(ctx context.Context, conversation, todoID string) (told bool) {
	b.leaders().Read(ctx, func(_ map[string][]Message, entries map[string]bool) {
		told = LegacyGrant(entries, conversation, todoID)
	})
	return told
}

// LegacyGrant reports whether entries say so. The former key's separator, a NUL, could not be stored as JSON.
func LegacyGrant(entries map[string]bool, conversation, todoID string) bool {
	return entries[LegacyKey(conversation, todoID)] || entries[conversation+"\x00"+todoID]
}

// RememberLegacy keeps that evidence, by LegacyKey.
func (b *Ledger) RememberLegacy(ctx context.Context, keys []string) {
	if len(keys) == 0 {
		return
	}
	b.leaders().Settle(ctx, func(told map[string]bool) bool {
		for _, key := range keys {
			told[key] = true
		}
		return true
	})
}
