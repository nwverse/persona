package relay

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
)

type hop struct {
	Hop int       `json:"hop"`
	At  time.Time `json:"at"`
	// LastDeliveryID is the client message id of the delivered A2A event that wrote this hop, when there is one.
	LastDeliveryID string `json:"last_delivery_id,omitempty"`
	// From: the conversation whose request this one works on and has not answered yet (#7391); "" when its work is the
	// user's or was answered.
	From string `json:"from,omitempty"`
}

// hopTo is the hop a message from → to would be, and whether it is an answer: the first message back to the conversation
// whose request from works on.
func (b *Ledger) hopTo(from, to string, now time.Time) (int, bool) {
	h, ok := b.st.Hops[from]
	return a2ahop.NextHop(h.Hop, h.At, h.From, ok, to, now, HopMemory)
}

// HopCheck is the hop an A2A message from → to is, and whether it is an answer. Past maxHops one that is not the main
// conversation's needs verify to prove that the user spoke to from since. verify reads transcripts, so it runs without the
// lock, and counts only while from's hop is the one it was asked about. A state that cannot be read limits nothing.
func (b *Ledger) HopCheck(ctx context.Context, from, to a2ahop.Ref, now time.Time, fromMain bool, maxHops int, verify a2ahop.HopVerifier) (int, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return 0, false, nil
	}
	n, answer := b.hopTo(from.Session, to.Session, now)
	if n > maxHops && !fromMain {
		h := b.st.Hops[from.Session]
		last := b.external.Last(from.Session, now, HopMemory)
		b.mu.Unlock()
		itemID, short, proven := verify(a2ahop.Hop{Hop: h.Hop, At: h.At, LastDeliveryID: h.LastDeliveryID, From: h.From}, last)
		resetAt := time.Now().UTC()
		b.mu.Lock()
		cur, exists := b.st.Hops[from.Session]
		if proven {
			// A delivery or another send may have changed the hop while we read; never clear a newer round.
			proven = b.load(ctx) && exists && cur.Hop == h.Hop && cur.From == h.From &&
				cur.LastDeliveryID == h.LastDeliveryID && cur.At.Equal(h.At) &&
				b.external.Claim(from.Session, last, itemID, short, resetAt)
		}
		if !proven {
			return 0, false, fmt.Errorf(
				"%w: this would be hop %d from the user's own message (at most %d). Tell the user what you have instead",
				a2ahop.ErrA2AUnavailable, n, maxHops,
			)
		}
		delete(b.st.Hops, from.Session)
		b.roundsFrom[from.Session] = resetAt
		b.saveSoon()
		n, answer = 1, false
	} else if n > maxHops {
		n = maxHops
	}
	if turns := relaypriority.CountDirectionTurns(from.Session, to.Session, now, roundWindow, b.roundsFrom, b.sent, b.a2aSent); turns > 2*RoundsMax {
		return 0, false, fmt.Errorf(
			"%w: these two sessions have gone back and forth more than %d times in the last %d minutes (no word from the user in between). Stop the exchange and tell the user where it stands",
			a2ahop.ErrA2AUnavailable, RoundsMax, int(roundWindow.Minutes()),
		)
	}
	return n, answer, nil
}

// TakeHopAnswer: the request session works on is answered now.
func (b *Ledger) TakeHopAnswer(ctx context.Context, session string) {
	if session == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return
	}
	if h, ok := b.st.Hops[session]; ok && h.From != "" {
		h.From = ""
		b.st.Hops[session] = h
		b.saveSoon()
	}
}

// ObserveHop: event e of t went in, and its receiver works on it from now on.
func (b *Ledger) ObserveHop(ctx context.Context, t *a2ahop.Task, e a2ahop.Event) {
	if t == nil || t.Launch != nil || t.SourceSession == "" || t.TargetSession == "" || t.Hop <= 0 {
		return
	}
	from, to := t.SourceSession, t.TargetSession
	answer := t.HopAnswer
	if e.Kind != "message" {
		from, to = t.TargetSession, t.SourceSession
		answer = true
	}
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.load(ctx) {
		return
	}
	if b.a2aSent == nil {
		b.a2aSent = map[[2]string][]time.Time{}
	}
	for k, ts := range b.a2aSent {
		kept := ts[:0]
		for _, at := range ts {
			if now.Sub(at) < max(RateWindow, roundWindow) {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(b.a2aSent, k)
		} else {
			b.a2aSent[k] = kept
		}
	}
	key := [2]string{from, to}
	b.a2aSent[key] = append(b.a2aSent[key], now)
	h := hop{Hop: t.Hop, At: now, From: from, LastDeliveryID: a2ahop.DeliveryID(t.ID, e.Seq)}
	if answer {
		h.From = ""
		if old, ok := b.st.Hops[to]; ok && now.Sub(old.At) <= HopMemory {
			h.From = old.From
		}
	}
	b.st.Hops[to] = h
	b.saveSoon()
}

// FindQueued is the first message of id's queue that pred names, as far as this hub has read it. pred is asked under the lock.
func (b *Ledger) FindQueued(id string, pred func(a2ahop.Conv) bool) (a2ahop.Conv, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.st.Queue.of(id) {
		if c := ToHopConv(m); pred(c) {
			return c, true
		}
	}
	return a2ahop.Conv{}, false
}

// TakeQueued takes the messages pick names out of a conversation's queue, for an agent that gets them during its turn.
// durable: only once that is saved. reserve: they are shown, and stay.
func (b *Ledger) TakeQueued(conversation string, durable, reserve bool, pick func(a2ahop.Conv) bool) []a2ahop.Conv {
	take := b.delivery().Take
	if reserve {
		take = b.delivery().Look
	} else if durable {
		take = b.delivery().TakeSaved
	}
	msgs := take(context.Background(), conversation, func(m Message) bool { return pick(ToHopConv(m)) })
	out := make([]a2ahop.Conv, len(msgs))
	for i, m := range msgs {
		out[i] = ToHopConv(m)
	}
	return out
}

// RestoreQueued puts messages TakeQueued took back first, but for those a newer copy of whose card waits.
func (b *Ledger) RestoreQueued(conversation string, msgs []a2ahop.Conv) bool {
	back := make([]Message, len(msgs))
	for i, c := range msgs {
		back[i] = FromHopConv(c)
	}
	return conversation != "" && b.delivery().PutBack(context.Background(), conversation, back, func(x, y Message) bool {
		return x.CardRouted == y.CardRouted && x.Card == y.Card && x.At.Equal(y.At)
	})
}

// ToHopConv is m in the neutral shape the A2A engine has.
// Raw retains the original value so queue/deliver/restore calls preserve the
// non-persisted LaterID and exact identity.
func ToHopConv(m Message) a2ahop.Conv {
	// A nil concrete pointer must stay a nil interface: assigning it straight
	// into an `any` projection field boxes a non-nil interface carrying a nil
	// pointer, which makes engine nil checks such as readyInTurn's Quote == nil
	// misclassify ordinary relays as quoted ones.
	var quote any
	if m.Quote != nil {
		quote = m.Quote
	}
	var chat any
	if m.Chat != nil {
		chat = m.Chat
	}
	return a2ahop.Conv{
		Raw:                  m,
		OnceID:               m.OnceID,
		TodoDeliveryID:       m.TodoDeliveryID,
		Signals:              m.Signals,
		From:                 m.From,
		FromTitle:            m.FromTitle,
		Tool:                 m.Tool,
		Text:                 m.Text,
		Hop:                  m.Hop,
		At:                   m.At,
		Withdrawn:            m.Withdrawn,
		DoubtedAt:            m.DoubtedAt,
		State:                m.State,
		ReportKind:           m.ReportKind,
		Key:                  m.Key,
		Title:                m.Title,
		Card:                 m.Card,
		CardCreatedAt:        m.CardCreatedAt,
		CardRouted:           m.CardRouted,
		CardRetried:          m.CardRetried,
		CardQuestion:         m.CardQuestion,
		CardAnswer:           m.CardAnswer,
		Internal:             m.Internal,
		Urgent:               m.Urgent,
		Interject:            m.Interject,
		InterruptAttempted:   m.InterruptAttempted,
		QueuedAt:             m.QueuedAt,
		Depth:                m.Depth,
		DecisionAt:           m.DecisionAt,
		Owner:                m.Owner,
		Private:              m.Private,
		Continuation:         m.Continuation,
		ContinuationDigest:   m.ContinuationDigest,
		ApprovalResultMarker: m.ApprovalResultMarker,
		Answer:               m.Answer,
		Due:                  m.Due,
		TriedAt:              m.TriedAt,
		Looks:                m.Looks,
		LookAfter:            m.LookAfter,
		ConfirmFails:         m.ConfirmFails,
		DeliveryQueued:       m.DeliveryQueued,
		Quote:                quote,
		Chat:                 chat,
		Handover:             m.Handover,
		Answers:              m.Answers,
		DeferredWake:         m.DeferredWake,
		NoWake:               m.NoWake,
		WakeAt:               m.WakeAt,
		LookBy:               m.LookBy,
		LookByTold:           m.LookByTold,
		Priority:             m.Priority,
		QueueAlerted:         m.QueueAlerted,
		FoldCount:            m.FoldCount, ContentTaint: m.ContentTaint,
	}
}

// FromHopConv is the message behind c, the very one ToHopConv was given when Raw
// has it. Convs constructed inside the engine without Raw are
// rebuilt field by field.
func FromHopConv(c a2ahop.Conv) Message {
	switch r := c.Raw.(type) {
	case Message:
		return r
	case *Message:
		if r != nil {
			return *r
		}
	}
	return Message{
		OnceID:               c.OnceID,
		TodoDeliveryID:       c.TodoDeliveryID,
		Signals:              c.Signals,
		From:                 c.From,
		FromTitle:            c.FromTitle,
		Tool:                 c.Tool,
		Text:                 c.Text,
		Hop:                  c.Hop,
		At:                   c.At,
		Withdrawn:            c.Withdrawn,
		DoubtedAt:            c.DoubtedAt,
		State:                c.State,
		ReportKind:           c.ReportKind,
		Key:                  c.Key,
		Title:                c.Title,
		Card:                 c.Card,
		CardCreatedAt:        c.CardCreatedAt,
		CardRouted:           c.CardRouted,
		CardRetried:          c.CardRetried,
		CardQuestion:         c.CardQuestion,
		CardAnswer:           c.CardAnswer,
		Internal:             c.Internal,
		Urgent:               c.Urgent,
		Interject:            c.Interject,
		InterruptAttempted:   c.InterruptAttempted,
		QueuedAt:             c.QueuedAt,
		Depth:                c.Depth,
		DecisionAt:           c.DecisionAt,
		Owner:                c.Owner,
		Private:              c.Private,
		Continuation:         c.Continuation,
		ContinuationDigest:   c.ContinuationDigest,
		ApprovalResultMarker: c.ApprovalResultMarker,
		Answer:               c.Answer,
		Due:                  c.Due,
		TriedAt:              c.TriedAt,
		Looks:                c.Looks,
		LookAfter:            c.LookAfter,
		ConfirmFails:         c.ConfirmFails,
		DeliveryQueued:       c.DeliveryQueued,
		Quote:                relayRequestFromAny(c.Quote),
		Chat:                 chatReplyFromAny(c.Chat),
		Handover:             c.Handover,
		Answers:              c.Answers,
		DeferredWake:         c.DeferredWake,
		NoWake:               c.NoWake,
		WakeAt:               c.WakeAt,
		LookBy:               c.LookBy,
		LookByTold:           c.LookByTold,
		Priority:             c.Priority,
		QueueAlerted:         c.QueueAlerted,
		FoldCount:            c.FoldCount, ContentTaint: c.ContentTaint,
	}
}

func relayRequestFromAny(v any) *quoteverify.Request {
	if q, ok := v.(*quoteverify.Request); ok {
		return q
	}
	return nil
}

func chatReplyFromAny(v any) *ChatReply {
	if c, ok := v.(*ChatReply); ok {
		return c
	}
	return nil
}
