package relay

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// PrepareAttempt saves the head of to's queue as next, before it is sent: a hub stopped during the send must find the mark
// when it starts. owned: the head still was queued before and in that save; any other is left alone.
func (b *Ledger) PrepareAttempt(to string, queued, next Message) (owned bool, err error) {
	return b.delivery().Attempt(to, queued, next, SameValue)
}

// RecordDoubt notes that nobody knows whether msg, which is being sent to to, arrived. For a message that opens a supervised
// turn that is kept with the queued one too, since a restart loses the tries and a confirmation may rewrite the head's
// signals while the send is under way (#5732). It returns msg with the note; saved: it is still queued and that is saved.
func (b *Ledger) RecordDoubt(to string, msg Message) (noted Message, saved bool) {
	saved = b.delivery().DoubtQueued(to, MessageID(to, msg), cmp.Or(msg.DoubtedAt, msg.TriedAt), func(m Message) string { return MessageID(to, m) },
		func(since time.Time) func(Message) Message {
			if !msg.HoldsSupervisionTurn() {
				return nil
			}
			msg.DoubtedAt = since
			return func(m Message) Message {
				supervisequeue.SaveCheck((*Stored)(&m), (*Stored)(&msg))
				return m
			}
		})
	return msg, saved
}

// NoteDoubt remembers since when nobody knows whether msg arrived at to; Doubted is that time, and ForgetDoubt says that
// it is known now.
func (b *Ledger) NoteDoubt(to string, msg Message, tried time.Time) time.Time {
	return b.delivery().NoteDoubt(MessageID(to, msg), tried)
}

func (b *Ledger) Doubted(to string, msg Message) (since time.Time, ok bool) {
	return b.delivery().Doubted(MessageID(to, msg))
}

func (b *Ledger) ForgetDoubt(to string, msg Message) { b.delivery().Settled(MessageID(to, msg)) }

// NoteDirectMiss has a message that was queued after its direct try failed wait like one whose try from the queue did.
func (b *Ledger) NoteDirectMiss(to string, msg Message, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tries.Missed(to, MessageID(to, msg), now)
}
