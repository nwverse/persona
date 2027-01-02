package relay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

const (
	pairMax   = 20 // messages from one conversation to another …
	senderMax = 30 // … and from one conversation to any (a cost cap: past it they queue, #10400) …
	// RateWindow is how long those are counted …
	RateWindow = 10 * time.Minute
	newMax     = 3  // conversations one conversation opens in RateWindow …
	newMainMax = 10 // … and the main conversation, the owner's dispatch center

	// RoundsMax is how many round trips two conversations may make in roundWindow without a word from the user.
	RoundsMax   = 6
	roundWindow = time.Hour
	queueMax    = 5 // messages from one conversation to another waiting for the rate; past it a send is refused

	// NewKey stands for the receiver of a conversation_new, which has no id yet.
	NewKey = "new"
)

// Route is where a message comes from, as far as the limits go (#10099).
type Route = routeRecord

type routeRecord struct {
	FromMain    bool     // the main conversation is never refused for its hop: its request is the owner's
	Supervisors []string // the leader conversations, counted per pair only when the main conversation writes to them
	// Quote: the owner's message the hub verified this send carries (conversation/message id), written within HopMemory.
	Quote string
	// Queue: past the rate the message waits for the window instead of being refused (Admission.Due).
	Queue bool
	// MaxHops is how far from the user's own message work may be handed on.
	MaxHops int
}

// Admission is what ReserveSend decided for a message.
type Admission = admissionRecord

type admissionRecord struct {
	Hop    int
	Answer bool
	Due    time.Time // past the rate: when the window has room for it (zero: it may go now)
	Free   bool      // it carries the owner's words and counted nothing
	Count  int       // the count that put it past the rate, what it counts, and its limit
	What   string
	Limit  int
}

// ReserveSend checks a message from → to and counts it when it may go (#10400).
func (b *Ledger) ReserveSend(r Route, from, to string, now time.Time) (Admission, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(context.Background()) {
		return Admission{}, errors.New("the relay state could not be read")
	}
	a, err := b.reserve(r, from, to, now)
	if err == nil && a.Answer {
		b.saveRows(from)
	}
	return a, err
}

func (b *Ledger) reserve(r Route, from, to string, now time.Time) (Admission, error) {
	supervisequeue.PruneSentWindow(b.sent, now, max(RateWindow, roundWindow))
	if r.Quote != "" && to != NewKey {
		for k, at := range b.quoted {
			if now.Sub(at) > HopMemory {
				delete(b.quoted, k)
			}
		}
		key := to + "|" + r.Quote
		if _, used := b.quoted[key]; !used {
			b.quoted[key] = now
			return Admission{Hop: 1, Free: true}, nil
		}
	}
	hop, answer := b.hopTo(from, to, now)
	if hop > r.MaxHops {
		if !r.FromMain {
			return Admission{}, fmt.Errorf("not sent: this would be hop %d from the user's own message (at most %d). Tell the user what you have instead", hop, r.MaxHops)
		}
		hop = r.MaxHops
	}
	if to != NewKey {
		if n := b.turns(from, to, now); n > 2*RoundsMax {
			return Admission{}, fmt.Errorf("not sent: this conversation and that one have gone back and forth more than %d times in the last %d minutes (no word from the user in between). Stop the exchange and tell the user where it stands", RoundsMax, int(roundWindow.Minutes()))
		}
	}
	pairTs, fromTs := supervisequeue.CollectSentWindow(b.sent, from, to, now, RateWindow, r.FromMain, r.Supervisors)
	a := Admission{Hop: hop, Answer: answer}
	if to == NewKey {
		limit := newMax
		if r.FromMain {
			limit = newMainMax
		}
		if len(pairTs) >= limit {
			return Admission{}, fmt.Errorf("not sent: %d conversations started from this one in the last %d minutes already (at most %d)", len(pairTs), int(RateWindow.Minutes()), limit)
		}
	} else {
		due, count, limit, what := supervisequeue.RelayRateDue(pairTs, fromTs, RateWindow, pairMax, senderMax, r.FromMain && slices.Contains(r.Supervisors, to))
		a.Count, a.Limit = count, limit
		if !due.IsZero() && due.After(now) {
			if !r.Queue {
				return Admission{}, fmt.Errorf("not sent: %d %s in the last %d minutes already (at most %d)", a.Count, what, int(RateWindow.Minutes()), a.Limit)
			}
			waiting := 0
			for _, m := range b.st.Queue.of(to) {
				if m.From == from && m.Due.After(now) {
					waiting++
				}
			}
			if waiting >= queueMax {
				return Admission{}, BacklogFull(waiting, queueMax)
			}
			a.Due, a.What = due, what
		}
	}
	at := now
	if !a.Due.IsZero() {
		at = a.Due // its place in the window is when it goes in
	}
	b.sent[[2]string{from, to}] = append(b.sent[[2]string{from, to}], at)
	if answer {
		h := b.st.Hops[from]
		h.From = "" // answered: another message back is a new request
		b.st.Hops[from] = h
	}
	return a, nil
}

// turns counts the messages between the two since the later of them last heard the user.
func (b *Ledger) turns(from, to string, now time.Time) int {
	since := now.Add(-roundWindow)
	for _, id := range []string{from, to} {
		if at, ok := b.roundsFrom[id]; ok && at.After(since) {
			since = at
		}
	}
	return supervisequeue.CountRelayTurns(b.sent[[2]string{from, to}], b.sent[[2]string{to, from}], since, now)
}

// RefundSend gives back the place a message from → to counted at took when it did not go.
func (b *Ledger) RefundSend(from, to string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]string{from, to}
	if i := slices.Index(b.sent[k], at); i >= 0 {
		b.sent[k] = slices.Delete(b.sent[k], i, i+1)
	}
}
