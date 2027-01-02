package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// Use the same two-minute window as the conversation relay. OwnerWork records verified direct input.
func recentOwnerInput(limits relay.Timing, t todobook.Todo, now time.Time) bool {
	for _, a := range t.Agents {
		if t.Supervision != nil && a.ReleasedAt == nil && a.DismissedAt == nil {
			if w := t.Supervision.OwnerSessionWork(a.MachineID, a.SessionID); w != nil && w.Instruction != nil {
				if age := now.Sub(w.Instruction.At); age >= 0 && age < limits.Present {
					return true
				}
			}
		}
	}
	return false
}

// An owner wait is an idle-shaped stop whose work identity is stored with the wait (including older outbox entries).
func ownerWaitSignal(t todobook.Todo, g supervisequeue.Signal) bool {
	return g.Kind == supervisequeue.SigIdle && t.Supervision != nil && t.Supervision.Waits != nil &&
		g.Key == t.Supervision.Waits.Work.UTC().Format(time.RFC3339Nano)
}

func routineSupervisionSuppressed(limits relay.Timing, t todobook.Todo, g supervisequeue.Signal, now time.Time) bool {
	return routineSupervisionSuppressedAt(limits, t, g, now, true)
}

func routineSupervisionSuppressedAt(limits relay.Timing, t todobook.Todo, g supervisequeue.Signal, now time.Time, includeOwnerInput bool) bool {
	switch g.Kind {
	case supervisequeue.SigOwnerPresent:
		// Only the generic reminder is redundant; expired cards still need the supervisor's direct path.
		key, _, waiting := ownerPresentTodoWait(t)
		return includeOwnerInput && waiting && g.Key == key && recentOwnerInput(limits, t, now)
	case supervisequeue.SigIdle:
		if g.Handoff || ownerWaitSignal(t, g) || t.DoneAt == nil && g.SupervisorFollowUp() {
			return false // deliver the decision or handoff itself
		}
	case supervisequeue.SigOrphaned, supervisequeue.SigEstimateDue, supervisequeue.SigOverdue, supervisequeue.SigStalled, supervisequeue.SigForegroundStalled, supervisequeue.SigNoProgress, supervisequeue.SigUnjudged, supervisequeue.SigInterrupted, supervisequeue.SigOutageRecovery:
	default:
		return false
	}
	return t.DoneAt != nil || ownerwait.SuppressesRoutineSignal(triageReviewState(t), g.Kind == supervisequeue.SigStalled) ||
		t.Supervision != nil && t.Supervision.Waits != nil || includeOwnerInput && recentOwnerInput(limits, t, now)
}

// signalAgain raises g, which the watch works out anew at each pass. Suppressed signals are not written;
// only one held back solely for recent owner input keeps its task attended in sweepMatters when queueable.
func (s *Service) signalAgain(ctx context.Context, g supervisequeue.Signal, now time.Time) {
	if g.Kind == supervisequeue.SigStalled || g.Kind == supervisequeue.SigNoProgress {
		if handled, known := s.stalledHandled(ctx, g.Todo, g.Kind, g.Session, g.Key); known && handled {
			return
		}
	}
	if t, ok := s.book().Now(g.Todo); ok {
		byWait := routineSupervisionSuppressedAt(relay.Timing{}, t, g, time.Time{}, false) || s.ownerCardSuppressesIdle(t, g)
		if byWait || routineSupervisionSuppressedAt(s.relays.Timings(), t, g, now, true) {
			if g.AskOnly = true; !byWait && s.signalReplacing(nil, g) {
				s.supervise.heldBack.Add(g.Todo)
			}
			return
		}
	}
	s.signal(g)
}

func (s *Service) routineSignalSuppressed(g supervisequeue.Signal, now time.Time) bool {
	t, ok := s.book().Now(g.Todo)
	return ok && (routineSupervisionSuppressedAt(s.relays.Timings(), t, g, now, true) || s.ownerCardSuppressesIdle(t, g))
}

func (s *Service) routineSignalSuppressedByWait(g supervisequeue.Signal) bool {
	t, ok := s.book().Now(g.Todo)
	return ok && (routineSupervisionSuppressedAt(relay.Timing{}, t, g, time.Time{}, false) || s.ownerCardSuppressesIdle(t, g))
}

func (s *Service) ownerCardSuppressesIdle(t todobook.Todo, g supervisequeue.Signal) bool {
	return g.Kind == supervisequeue.SigIdle && !g.Handoff && !g.SupervisorFollowUp() &&
		t.Supervision != nil && (ownerWaitSignal(t, g) || t.Supervision.StateOf(t) == todobook.ReviewNeedsUser) &&
		s.ownerCardAlreadyPending(t)
}
