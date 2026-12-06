package assistant

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// The availability metrics' side of the root package (#24055, availability.go): what the metrics read of the rest of
// the assistant — the acceptance book's answered cards, the open to-dos and the conversations with system messages
// waiting — as methods whose words the metrics can name on their own, each a read of a book the root keeps.

// availRound is one round of an assistant conversation: who started it (the round* constants and the message
// sources) and when it started.
type availRound struct {
	source  string
	started time.Time
}

// availBook is the rounds the manager saw, in memory: a restart loses the round under way. The metrics' own book
// (availWaitBook, availability.go) stands beside it and reaches it through the four methods below, which take its
// lock on their own; a caller of theirs holds no lock of this book.
type availBook struct {
	mu     sync.Mutex
	rounds map[[2]string]availRound // the rounds under way
	ended  map[[2]string]availRound // each conversation's latest round that ended (availLastRound)
}

// init makes the maps on first use; with b.mu held.
func (b *availBook) init() {
	if b.rounds == nil {
		b.rounds, b.ended = map[[2]string]availRound{}, map[[2]string]availRound{}
	}
}

// availRoundOpen is the round under way in machine's conversation session: who started it and when; false when none
// is.
func (s *Service) availRoundOpen(machine, session string) (source string, started time.Time, open bool) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	round, open := b.rounds[[2]string{machine, session}]
	return round.source, round.started, open
}

// availRoundStarts notes a round from source starting in machine's conversation session at at, in place of any round
// still in the book for it.
func (s *Service) availRoundStarts(machine, session, source string, at time.Time) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	b.rounds[[2]string{machine, session}] = availRound{source: source, started: at}
}

// availRoundRenamed makes the open round of machine's conversation session to's when it is from's (a round seen
// starting before its source was known); false when none is open or it has another source.
func (s *Service) availRoundRenamed(machine, session, from, to string) bool {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	k := [2]string{machine, session}
	round, open := b.rounds[k]
	if !open || round.source != from {
		return false
	}
	round.source = to
	b.rounds[k] = round
	return true
}

// availRoundEnds takes the round of machine's conversation session out of the book as it ends and keeps it as the
// conversation's latest (availLastRound): who started it and when; false when none was under way.
func (s *Service) availRoundEnds(machine, session string) (source string, started time.Time, ok bool) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]string{machine, session}
	round, ok := b.rounds[k]
	if !ok {
		return source, started, false
	}
	b.init()
	delete(b.rounds, k)
	b.ended[k] = round
	return round.source, round.started, true
}

// availLastRound is machine's assistant conversation session's latest round that ended, as this manager saw it start
// (its source: who started it); false when none ended since the manager started.
func (s *Service) availLastRound(machine, session string) (availRound, bool) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	round, ok := b.ended[[2]string{machine, session}]
	return round, ok
}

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

// availWorkEvents are the work events since since, oldest first; false when the assistant runs without a database.
func (s *Service) availWorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error) {
	st := s.workDB()
	if st == nil {
		return nil, false, nil
	}
	events, err := st.WorkEvents(ctx, since)
	return events, true, err
}

// reworkedSinceAccepted is how many times the task was sent back since it was last accepted (by anyone: a
// conversation, a task leader, the independent reviewer), the review just written counted when it is a rework and
// passed over when it is the acceptance being recorded. Out of the ledger's reviews, of which it keeps the last 20.
func (v Supervision) reworkedSinceAccepted() int {
	n := 0
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		switch r := v.Reviews[i]; {
		case r.Verdict == reviewRework:
			n++
		case r.Verdict == reviewAccepted && i < len(v.Reviews)-1:
			return n
		}
	}
	return n
}

// taskReviewed records conversation self's review of task todo: verdict as written, v the task's ledger after it.
func (s *Service) taskReviewed(ctx context.Context, self, todo, verdict string, v Supervision) {
	s.taskReviewedBy(ctx, self, todo, verdict, v.Round, v.reworkedSinceAccepted())
}

// leaderTaskReviewed records task leader agent lead's review of its worker task todo, by what the agent's node lists
// it running on.
func (s *Service) leaderTaskReviewed(lead TodoAgent, todo, verdict string, v Supervision) {
	s.leaderTaskReviewedBy(lead.MachineID, lead.SessionID, todo, verdict, v.Round, v.reworkedSinceAccepted())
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
