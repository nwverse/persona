package relay

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// CardRoutes is where the cards are now. It is asked under the ledger's lock, and takes the cards' own after it.
type CardRoutes interface {
	// LiveRung is the conversation, and its computer, that has the card msg brought to to; carried: that very occurrence is
	// live somewhere.
	LiveRung(to string, msg Message, now time.Time) (rung, machine string, carried bool)
	// WakePending reports whether that occurrence still waits at to.
	WakePending(to string, msg Message, now time.Time) bool
}

// EnqueueRoutedCard queues msg, which brings a card, for the conversation that has the card now: rung, on machine. That is
// to on home unless the card moved meanwhile. ok false: it is not queued, since the state could not be read (no rung) or
// saved.
func (b *Ledger) EnqueueRoutedCard(to, home string, msg Message, routes CardRoutes) (rung, machine string, ok bool) {
	rung, machine = to, home
	saved, err := CommitRoute(context.Background(), &b.mu, queues{b}, func(all map[string][]Message) (string, Message, bool) {
		now := time.Now().UTC()
		live, on, _ := routes.LiveRung(to, msg, now)
		rung, machine = cmp.Or(live, to), cmp.Or(on, home)
		msg.QueuedAt, msg.Depth = now, len(all[rung])+1
		return rung, msg, true
	}, nil)
	if errors.Is(err, ErrUnreadable) {
		return "", "", false
	}
	return rung, machine, saved
}

// TakeOverCard queues msg for who takes its card over: take moves the card under the ledger's lock, and says to whom, or
// that there is nothing to queue. putBack undoes that when the queue cannot be saved. duplicate: msg waits there already.
func (b *Ledger) TakeOverCard(ctx context.Context, msg Message, take func() (to string, ok bool), putBack func()) (saved, duplicate bool, err error) {
	saved, err = CommitRoute(ctx, &b.mu, queues{b}, func(all map[string][]Message) (string, Message, bool) {
		to, ok := take()
		if !ok {
			return "", msg, false
		}
		id := MessageID(to, msg)
		duplicate = slices.ContainsFunc(all[to], func(m Message) bool { return MessageID(to, m) == id })
		return to, msg, !duplicate
	}, putBack)
	return saved, duplicate, err
}

func (b *Ledger) reserved(id string) bool { return b.retiring[id] > 0 || b.passing[id] > 0 }

// IsReserved: nothing goes into id now, since its queue is about to change hands.
func (b *Ledger) IsReserved(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reserved(id)
}

func countUp(counts *map[string]int, id string) {
	if *counts == nil {
		*counts = map[string]int{}
	}
	(*counts)[id]++
}

func countDown(counts map[string]int, id string) {
	if counts[id]--; counts[id] <= 0 {
		delete(counts, id)
	}
}

// HoldDrain has nothing go into id until the returned function is called. It is no sign that id is given up.
func (b *Ledger) HoldDrain(id string) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	countUp(&b.passing, id)
	return sync.OnceFunc(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		countDown(b.passing, id)
	})
}

// RetiringKeys are the conversations that are given up, sorted.
func (b *Ledger) RetiringKeys() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.retiring))
}

// ReserveIfIdle gives id up unless something is going into it, and reports whether it did. ReleaseRung takes that back,
// however many had given it up.
func (b *Ledger) ReserveIfIdle(ctx context.Context, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) || b.sending.Sending(id) {
		return false
	}
	if b.retiring == nil {
		b.retiring = map[string]int{}
	}
	b.retiring[id] = 1
	return true
}

func (b *Ledger) ReleaseRung(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.retiring, id)
}

// Vacated is what waits for a background supervisor that is given up.
type Vacated = vacatedRecord

type vacatedRecord struct {
	Cards []string // the cards its messages bring
	// Sent are the signals of its supervision messages that were tried or taken back: they are not told again.
	Sent []supervisequeue.Signal
	// Head is the message on its way, if any.
	Head    Message
	Sending bool
}

// VacateBackground gives old up, and says what waits there. createdAt is when a card was made, for a message of an older
// hub that does not say; it is asked under the lock. ok false: the state cannot be read, and old is not given up.
func (b *Ledger) VacateBackground(ctx context.Context, old string, createdAt func(card string) (time.Time, bool)) (v Vacated, ok bool) {
	ok = b.delivery().vacate(ctx, old, func(id string) { countUp(&b.retiring, id) }, func(queue []Message, sending bool) {
		for _, m := range queue {
			if m.Tool == SuperviseTool && m.Signals != "" && m.pinned() {
				signals, _ := m.signals()
				v.Sent = append(v.Sent, signals...)
			}
			if m.Card != "" {
				v.Cards = append(v.Cards, m.Card)
			}
		}
		if sending && len(queue) > 0 {
			v.Head, v.Sending = queue[0], true
			if v.Head.Card != "" && v.Head.CardCreatedAt.IsZero() {
				if at, known := createdAt(v.Head.Card); known {
					v.Head.CardCreatedAt = at
				}
			}
		}
	})
	return v, ok
}

// CancelVacate takes one VacateBackground back.
func (b *Ledger) CancelVacate(old string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	countDown(b.retiring, old)
}

// Relocation is where the messages for a background supervisor that is gone go now. It is asked under the ledger's lock,
// of one message at a time, and takes the cards' lock after it.
type Relocation interface {
	// Ready is asked first; false: the resolution is out of date, and nothing is done.
	Ready() bool
	// HandedOver hears of the hand-overs of the owner's words that go with the messages.
	HandedOver(ids []string)
	// Move takes msg's card along and says who gets it. to "" with stays false: nobody may, and msg goes nowhere. stays: its
	// card is with another by now, and msg stays until that is known.
	Move(msg Message) (to string, stays bool)
	// Stay: msg is on its way still, and its queue waits for it.
	Stay(head Message)
	// Emptied: nothing stays. head is what was on its way when the resolution was made, first what is first now.
	Emptied(head, first Message)
}

// ClearBackground moves what waits for old, which v was seen of, to to and others, as r says, and reports whether r was
// ready. No to: the messages stay until there is one. regathered: the supervision messages that were not tried are told
// again from their signals. cardsOnly: a message that brings no card stays.
func (b *Ledger) ClearBackground(old, to string, v Vacated, cardsOnly, regathered bool, r Relocation) bool {
	keep := to == "" // ordinary messages wait for later reconciliation (#5732)
	return b.delivery().Clear(old, r.Ready, func(queue []Message, sending bool) (stays []Message, goes []Moved[Message]) {
		first := queue[0]
		// Only the very message that was on its way then is left to its send. One that came back to the queue, or another
		// occurrence of its card, moves with the others.
		deferred := v.Sending && sending && first.Card == v.Head.Card && first.At.Equal(v.Head.At) && first.CardRouted == v.Head.CardRouted
		rest := queue
		if deferred {
			rest = queue[1:]
		}
		sent := func(m Message) bool { return m.Tool == SuperviseTool && m.Signals != "" && m.pinned() }
		var handovers []string
		var moving []Message
		for _, m := range rest {
			switch {
			case sent(m):
				stays = append(stays, m)
			case m.Tool == SuperviseTool && regathered:
				if to == "" {
					stays = append(stays, m)
				} // else it is told again from its signals
			case cardsOnly && m.Card == "" && m.Tool != SuperviseTool:
				stays = append(stays, m)
			default:
				if m.Handover != "" {
					handovers = append(handovers, m.Handover)
				} else if to == "" {
					stays = append(stays, m)
				}
				moving = append(moving, m)
			}
		}
		r.HandedOver(handovers)
		if to == "" {
			keep = len(stays) > 0 || deferred
			if deferred {
				stays = append([]Message{first}, stays...)
			}
			return stays, nil
		}
		for _, m := range moving {
			dst, stay := r.Move(m)
			if stay {
				stays = append(stays, m)
				continue
			}
			if dst == "" {
				continue
			}
			if !m.RetryStopped && !m.Withdrawn { // Only live sends start a new attempt at the new destination.
				m.OnceID = ""
				m.ClearAttemptState()
			}
			goes = append(goes, MovedTo(dst, m))
		}
		switch {
		case deferred:
			stays = append([]Message{first}, stays...) // its send takes it out, or has it go elsewhere
			r.Stay(first)
		case len(stays) > 0:
			keep = true
		default:
			r.Emptied(v.Head, first)
		}
		return stays, goes
	}, func() {
		if keep {
			countDown(b.retiring, old)
		} else {
			delete(b.retiring, old)
		}
	})
}
