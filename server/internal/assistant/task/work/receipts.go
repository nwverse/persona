package work

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// Receipt is the work stretch a turn settlement reserved and the reservation's position in it.
type Receipt struct {
	since    time.Time
	worked   bool
	reserved time.Time
}

// ReservedAt reports when this settlement marked the receipt.
func (r Receipt) ReservedAt() time.Time { return r.reserved }

// Since reports when the stretch began.
func (r Receipt) Since() time.Time { return r.since }

// Worked reports whether a start was heard for the stretch.
func (r Receipt) Worked() bool { return r.worked }

// ReserveReceipt claims the stretch's receipt under T and enters the judging gate. ok is false when the stretch
// already has a live receipt, when another judge owns the task (a missed start), or when judging is stopped. The
// returned leave only ends the judging Track; it never holds T. T is released before return.
func (s *State) ReserveReceipt(ctx context.Context, t book.Todo, missed bool) (context.Context, Receipt, func(), bool) {
	s.mu.Lock()
	since, worked := s.working[t.ID]
	if !worked {
		since = t.CreatedAt // a hub restarted since it began: count from the start
	}
	if r, ok := s.receipted[t.ID]; ok && !r.Before(since) && !missed || missed && s.cfg.judging.Has(t.ID) {
		s.mu.Unlock()
		return ctx, Receipt{since: since, worked: worked}, func() {}, false
	}
	ctx, leave, judged := s.cfg.judging.Track(ctx, t.ID)
	if !judged {
		s.mu.Unlock()
		return ctx, Receipt{since: since, worked: worked}, func() {}, false
	}
	reserved := s.now()
	s.receipted[t.ID] = reserved
	s.mu.Unlock()
	return ctx, Receipt{since: since, worked: worked, reserved: reserved}, leave, true
}

// ContinueReceipt re-reads the current stretch after a missed start was taken: when the new work start owns the
// reservation, the receipt now names that start.
func (s *State) ContinueReceipt(id string, r Receipt, started time.Time) Receipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.reserved.Before(started) && s.receipted[id].Equal(started) {
		r.reserved = started
	}
	since, worked := s.working[id]
	r.since, r.worked = since, worked
	return r
}

// WaitForAnswer drops the reservation of a stretch whose runtime is still between its tools and its answer, and
// remembers the session so a later answer update can retry the settle once.
func (s *State) WaitForAnswer(id, mid, sid string, since time.Time) {
	ref := SessionRef{MachineID: mid, SessionID: sid}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.working[id].After(since) {
		delete(s.receipted, id)
		if s.awaitingAnswer == nil {
			s.awaitingAnswer = map[SessionRef]bool{}
		}
		s.awaitingAnswer[ref] = true
	}
}

// ResumeWork returns the stretch the turn closes, backfilling it from prior when no start was recorded (a start the
// manager before knew, or a late list). An existing live start is never replaced. The caller decides whether the
// ledger's work must advance.
func (s *State) ResumeWork(id string, prior time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	work, started := s.working[id]
	if !started {
		work = prior // the stretch the receipt closed, as the manager before knew it
		s.working[id] = work
	}
	return work
}

// ReleaseReceipt gives back the reservation only while it is still the one this settlement made. A newer
// reservation (a missed turn or a new stretch) is left untouched.
func (s *State) ReleaseReceipt(id string, reserved time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return taskapp.ReleaseReceiptOnly(s.receipted, id, reserved)
}

// ReceiptForFailedStart marks a failed-to-start task's receipt at at so the next turn end does not settle it.
func (s *State) ReceiptForFailedStart(id string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.receipted == nil {
		s.receipted = map[string]time.Time{}
	}
	s.receipted[id] = at
}

// TakeAnswerRetry consumes the one answer retry remembered for a session.
func (s *State) TakeAnswerRetry(machine, sid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := SessionRef{MachineID: machine, SessionID: sid}
	ok := s.awaitingAnswer[ref]
	delete(s.awaitingAnswer, ref)
	return ok
}

// ClaimRecheck retains the earliest pending deadline for a receipt recheck and returns its release function. A later
// deadline does not replace an earlier one unless replace is set. The release removes the claim only while it still
// names at, so a stale timer callback cannot delete a replacement claim. The root owns timer arming and the recheck
// callback; this is pure state.
func (s *State) ClaimRecheck(ref SessionRef, at time.Time, replace bool) (func(), bool) {
	s.mu.Lock()
	if pending, ok := s.limitLooks[ref]; ok && !pending.After(at) && !replace {
		s.mu.Unlock()
		return func() {}, false
	}
	s.limitLooks[ref] = at
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.limitLooks[ref].Equal(at) {
			delete(s.limitLooks, ref)
		}
	}, true
}

// NewStageReply records the latest snippet key for a session and reports whether it changed. The key is the task
// id, the last text and the turn time truncated to microseconds.
func (s *State) NewStageReply(ref SessionRef, id, text string, at time.Time) bool {
	key := [3]string{id, text, at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stageReplies == nil {
		s.stageReplies = map[SessionRef][3]string{}
	}
	if s.stageReplies[ref] == key {
		return false
	}
	s.stageReplies[ref] = key
	return true
}

// ForgetMissingReplies drops stage reply entries of one machine whose sessions were not seen in the latest list.
func (s *State) ForgetMissingReplies(mid string, seen map[SessionRef]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ref := range s.stageReplies {
		if ref.MachineID == mid && !seen[ref] {
			delete(s.stageReplies, ref)
		}
	}
}

// HasReceipt reports whether a live receipt reservation exists for id.
func (s *State) HasReceipt(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.receipted[id]
	return ok
}

// ReceiptAt returns the current reservation and whether one exists.
func (s *State) ReceiptAt(id string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.receipted[id]
	return at, ok
}
