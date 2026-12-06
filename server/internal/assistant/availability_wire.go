package assistant

import (
	"cmp"
	"context"
	"slices"
	"time"
)

// The availability metrics' side of the root package (#24055, availability.go): what the metrics read of the rest of
// the assistant — the acceptance book's answered cards, the open to-dos and the conversations with system messages
// waiting — as methods whose words the metrics can name on their own, each a read of a book the root keeps.

// acceptedAsk is one answered task card as the root reads it out: the availability read takes its own taskAsk, which
// goes with the metrics (#24055).
type acceptedAsk struct {
	kind, who string
	after     float64
}

// availabilityAsks are the answered task cards since since, for supervise_withdraw_needs_user_test.go, which reads
// them by these names (#19908 owns that file).
func (s *Service) availabilityAsks(ctx context.Context, since time.Time) []acceptedAsk {
	var out []acceptedAsk
	for _, a := range s.availAsks(ctx, since) {
		out = append(out, acceptedAsk{kind: a.kind, who: a.who, after: a.after})
	}
	return out
}

// availAsks are the task cards (a supervised task's decision or conclusion, a deployed task's "Please verify") asked
// since since and answered, as the acceptance book still has them: by the owner, the task's supervisor, or by default
// at a reversible decision's deadline. A card whose task was closed or asked again is no longer in the book.
func (s *Service) availAsks(ctx context.Context, since time.Time) []taskAsk {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return nil
	}
	var out []taskAsk
	for _, a := range b.asks {
		if a == nil || a.AskedAt.Before(since) || a.AcceptedAt.IsZero() {
			continue
		}
		t := taskAsk{kind: "verify", who: askByOwner, after: max(a.AcceptedAt.Sub(a.AskedAt).Seconds(), 0)}
		switch {
		case decideAsk(a):
			t.kind = "decision"
		case a.Conclusion:
			t.kind = "conclusion"
		}
		switch {
		case a.ByDefault:
			t.who = askWhoDefault
		case a.BySupervisor, a.ByAssistant:
			t.who = askWhoSupervisor
		case a.Superseded:
			// Its supervisor moved on or took it back (supersedeDecision): ended without the owner's answer, never theirs.
			t.who = askWhoDismissed
		}
		out = append(out, t)
	}
	return out
}

// availabilityQueued are the conversations with system messages waiting now.
func (s *Service) availabilityQueued(ctx context.Context, now time.Time) []queuedNow {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return nil
	}
	var out []queuedNow
	for id, q := range b.st.Queue {
		if len(q) == 0 {
			continue
		}
		oldest := now
		for _, msg := range q {
			at := msg.QueuedAt
			if at.IsZero() {
				at = msg.At
			}
			if !at.IsZero() && at.Before(oldest) {
				oldest = at
			}
		}
		out = append(out, queuedNow{Conversation: id, Depth: len(q), OldestSeconds: now.Sub(oldest).Seconds()})
	}
	b.mu.Unlock()
	for i := range out {
		out[i].Main = s.isMain(ctx, out[i].Conversation)
	}
	slices.SortFunc(out, func(a, b queuedNow) int {
		return cmp.Or(cmp.Compare(b.OldestSeconds, a.OldestSeconds), cmp.Compare(a.Conversation, b.Conversation))
	})
	return out
}

// availOpenTasks is how many tasks are open now; -1 when the to-dos are not loaded.
func (s *Service) availOpenTasks() int {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if !s.todos.loaded {
		return -1
	}
	n := 0
	for _, t := range s.todos.todos {
		if t != nil && t.DoneAt == nil && !t.Cancelled() {
			n++
		}
	}
	return n
}
