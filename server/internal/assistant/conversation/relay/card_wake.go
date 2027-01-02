package relay

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardroute"
)

// CardWake keeps the input the hub sent, keyed by its transcript delivery ID.
type CardWake = cardWakeRecord

type cardWakeRecord struct {
	To       string  `json:"to"`
	Delivery string  `json:"delivery,omitempty"`
	Msg      Message `json:"msg"`
	Done     bool    `json:"done,omitempty"`
}

// retired preserves the identity until expiry so transport reconciliation cannot recreate a handled wake.
func (w CardWake) retired() CardWake {
	return CardWake{Done: true, To: w.To, Msg: Message{At: w.Msg.At, Card: w.Msg.Card, CardRouted: w.Msg.CardRouted}}
}

// WakeObservation is a wake as it was seen, which FinishCardWake finishes only if it still is that one.
type WakeObservation struct {
	id   string
	wake CardWake
}

func (o WakeObservation) ID() string     { return o.id }
func (o WakeObservation) Wake() CardWake { return o.wake }

func (b *Ledger) wakes() Outbox[Message, CardWake] {
	return NewOutbox(&b.mu, queues{b}, &b.tries, record[CardWake]{field: &b.st.CardWakes})
}

// RegisterCardWakes saves wakes by delivery id before their input is sent. One that is known stays as it is. A card that
// left its conversation meanwhile has nothing to wake there.
func (b *Ledger) RegisterCardWakes(ctx context.Context, wakes map[string]CardWake, routes CardRoutes) error {
	return b.wakes().Register(ctx, func(entries map[string]CardWake) bool {
		changed := false
		for id, wake := range wakes {
			if _, exists := entries[id]; exists {
				continue
			}
			if !wake.Msg.Owner && !routes.WakePending(wake.To, wake.Msg, time.Now()) {
				wake = wake.retired()
			}
			entries[id] = wake
			changed = true
		}
		return changed
	})
}

// RoutedWake is the wake of to under onceID that brought it somebody else's card; ok false: there is none.
func (b *Ledger) RoutedWake(ctx context.Context, to, onceID string) (wake CardWake, ok bool, err error) {
	if !b.wakes().Read(ctx, func(_ map[string][]Message, entries map[string]CardWake) {
		w := entries[onceID]
		if ok = w.To == to && w.Msg.Card != "" && !w.Msg.Owner; ok {
			wake = w
		}
	}) {
		return CardWake{}, false, ErrUnreadable
	}
	return wake, ok, nil
}

// RetireRoutedWakes completes only the wakes for the route occurrence of card that to just released.
func (b *Ledger) RetireRoutedWakes(ctx context.Context, to, card string, route cardroute.Snapshot) {
	b.wakes().Settle(ctx, func(entries map[string]CardWake) bool {
		changed := false
		for id, wake := range entries {
			wantAt := cardpolicy.RoutedWakeAt(wake.Msg.CardRouted, route.RoutedAt(), route.Held())
			if cardpolicy.RoutedWakeRetires(wake.Done, wake.Msg.Owner, wake.To, wake.Msg.Card, wake.Msg.At, to, card, wantAt) {
				entries[id] = wake.retired()
				changed = true
			}
		}
		return changed
	})
}

// ObserveCardWakes are the wakes of to that ended a turn without what they asked for, unless something waits for to or for
// physical, the session it runs in. ownerOnly: only the owner's answers. Until done is called nobody else is given them.
func (b *Ledger) ObserveCardWakes(ctx context.Context, to, physical string, ownerOnly bool) (found []WakeObservation, done func()) {
	done = b.hosts.Serial.BeginWakeCheck(to)
	b.wakes().Read(ctx, func(queues map[string][]Message, entries map[string]CardWake) {
		if len(entries) == 0 || len(queues[to]) > 0 || physical != to && len(queues[physical]) > 0 {
			return
		}
		for id, wake := range entries {
			if cardpolicy.WakeRecoverable(wake.Done, wake.To, to, wake.Msg.At, time.Now()) &&
				(!ownerOnly || wake.Msg.Owner && wake.Msg.Tool == AskAnswerTool) {
				found = append(found, WakeObservation{id: id, wake: wake})
			}
		}
	})
	return found, done
}

// FinishCardWake retires the observed wake and, in the same save, queues retry (nil: none) unless that was sent or waits
// already. false: nothing changed, since the wake is another one by now or that could not be saved.
func (b *Ledger) FinishCardWake(ctx context.Context, o WakeObservation, retry *Message) bool {
	r := NewReceiver(&b.mu, receiver{b: b, to: o.wake.To, now: time.Now().UTC()})
	finished, err := EnqueueNoted(ctx, r, record[CardWake]{field: &b.st.CardWakes}, func(entries map[string]CardWake, queue []Message) (map[string]CardWake, Message, bool, bool) {
		if entries[o.id] != o.wake {
			return nil, Message{}, false, false
		}
		var msg Message
		enqueue := false
		if retry != nil {
			if _, started := entries[retry.OnceID]; !started && !slices.ContainsFunc(queue, func(m Message) bool { return m.OnceID == retry.OnceID }) {
				msg, enqueue = *retry, true
			}
		}
		entries[o.id] = o.wake.retired()
		return entries, msg, enqueue, true
	})
	return finished && err == nil
}
