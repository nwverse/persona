package work

import (
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

// WorkStarted returns when one of the task's agents last started a turn. A missing entry returns the zero time;
// callers that must distinguish "never heard" use the comma-ok form or Stretch's created-at fallback.
func (s *State) WorkStarted(id string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.working[id]
}

// Started returns when one of the task's agents last started a turn and whether a start was recorded.
func (s *State) Started(id string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.working[id]
	return at, ok
}

// Stretch returns when the task's current work stretch began: its last agent turn start, or CreatedAt when no
// start was heard (a hub restarted since).
func (s *State) Stretch(t todobook.Todo) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return quiet.TaskStretch(t.ID, s.working, t.CreatedAt)
}

// TurnStartHeard reports whether a start of id's work was heard that no receipt closed yet, and whether a look is
// currently handling an end of it. Both facts share T with the reservation.
func (s *State) TurnStartHeard(id string) (heard, settling bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	work, started := s.working[id]
	receipt, receipted := s.receipted[id]
	return started && !(receipted && !receipt.Before(work)), s.cfg.judging.Has(id)
}

// FastReceiptAvailable reports whether the fast done-report path may shorten its settle wait: no send of more for
// the session is still out and the stretch has no live receipt.
func (s *State) FastReceiptAvailable(id, mid, sid string) bool {
	canon := s.cfg.host.Canonical(mid)
	s.mu.Lock()
	defer s.mu.Unlock()
	if held := s.sendsOut[[2]string{canon, sid}]; held != nil && held.held != "" {
		return false
	}
	since := s.working[id]
	receipted := s.receipted[id]
	return receipted.IsZero() || receipted.Before(since)
}

// ResumedActivity returns the reply-wait times and send-note times of the task's active agents together with
// whether any turn-settle timer is pending.
func (s *State) ResumedActivity(t todobook.Todo) (extra []time.Time, timer bool) {
	extra = s.cfg.replies.PendingTimes(t.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range t.Agents {
		if !a.Active() {
			continue
		}
		canon := s.cfg.host.Canonical(a.MachineID)
		if s.cfg.settle != nil {
			if _, _, _, has := s.cfg.settle.Lookup(SessionRef{MachineID: canon, SessionID: a.SessionID}); has {
				timer = true
			}
		}
		if o := s.sendsOut[[2]string{canon, a.SessionID}]; o != nil {
			for _, n := range o.notes {
				extra = append(extra, n.at)
			}
		}
	}
	return extra, timer
}

const maxClosedTurnLogs = 256

// ClosedTurnDecision is what a new turn does to a closed task.
type ClosedTurnDecision int

const (
	// ClosedTurnStays: other work: the task stays closed.
	ClosedTurnStays ClosedTurnDecision = iota
	// ClosedTurnOpens: the task opens again, and the turn is followed.
	ClosedTurnOpens
	// ClosedTurnHeld: a send that may reopen it is out: its answer decides.
	ClosedTurnHeld
)

// ClosedTurnReopens decides what a new turn of agent mid/sid does to closed task t.
func (s *State) ClosedTurnReopens(t todobook.Todo, mid, sid string) ClosedTurnDecision {
	if t.DoneBy != db.DoneByReview {
		return ClosedTurnOpens
	}
	if t.DoneAt == nil {
		return ClosedTurnStays
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.sendsOut[[2]string{mid, sid}]
	switch pending, answered := o.asking(t.ID, *t.DoneAt, s.now()); {
	case answered:
		return ClosedTurnOpens
	case pending:
		o.held, o.heldAt, o.ended = t.ID, *t.DoneAt, false
		return ClosedTurnHeld
	}
	return ClosedTurnStays
}

// FirstClosedDiagnostic records one ignored closed-turn diagnostic in the LRU slice; false when it was already
// recorded for this close and agent edge.
func (s *State) FirstClosedDiagnostic(t todobook.Todo, machine, session, format string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.DoneAt == nil {
		return false
	}
	return taskapp.TrackClosedTurnLog(&s.closedTurnLogs, closedTurnLog{
		todo: t.ID, machine: machine, session: session, doneAt: t.DoneAt.UTC(), format: format,
	}, maxClosedTurnLogs)
}

const closedTurnLoggedCap = 512

// FirstClosedEdge deduplicates a closed-turn edge diagnostic under the bounded seen map.
func (s *State) FirstClosedEdge(t todobook.Todo, mid, sid string, ended bool) bool {
	var doneAt int64
	if t.DoneAt != nil {
		doneAt = t.DoneAt.UnixNano()
	}
	key := closedTurnLogKey{todoID: t.ID, doneAt: doneAt, machine: mid, session: sid, ended: ended}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closedTurnLogged == nil {
		s.closedTurnLogged = map[closedTurnLogKey]struct{}{}
	}
	return taskapp.ShouldLogClosedTurn(&s.closedTurnLogged, key, closedTurnLoggedCap)
}

// RecordStretch records the current work start and advances a receipt reservation that belongs to it.
func (s *State) RecordStretch(id string, at time.Time, reserved ...time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.working[id] = at
	if len(reserved) > 0 && !reserved[0].IsZero() && s.receipted[id].Equal(reserved[0]) && reserved[0].Before(at) {
		s.receipted[id] = at
	}
}
