package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// Classify before taking the book lock. An urgent group can bypass
// batching, while exact floors and writes still in flight remain binding.
func (s *Service) gateDigestBatchesForPolicy(ctx context.Context, order []string, groups map[string][]supervisequeue.Signal, now time.Time, policy supervisionDigestPolicy, cooldown time.Duration) []string {
	if !policy.Holds() && cooldown <= 0 {
		return order
	}
	var out []string
	b := &s.supervise
	for _, to := range order {
		list, p := groups[to], policy.For(to)
		urgent := slices.ContainsFunc(list, func(g supervisequeue.Signal) bool { return relay.SignalClass(g).AtOnce() })
		if p.Interval() > 0 {
			// A round that waits for its turn also takes in what is new, so that it does not become two.
			list = slices.Clone(list)
			s.markPressing(list, maxTime(now, b.rounds.Last(to).Add(p.Interval())))
			urgent = !relay.AllWaitForRound(list) || len(s.queuedDigestSignals(to)) > 0
		} else if p.Enabled() {
			urgent, list = s.supervisionDigestMustWake(ctx, list)
		}
		b.mu.Lock()
		b.init()
		gap, last, perTodo := cooldown, b.told[to], p.Enabled()
		if p.Interval() > 0 {
			// The deadline follows the last round, which may have reached the conversation long after it was accepted.
			gap, last, perTodo = p.Interval(), b.rounds.Last(to), false
			b.rounds.HoldGathered(to, p.Interval())
			delete(b.batch, to)
		} else if p.Enabled() {
			gap = p.TodoInterval()
		}
		list = supervisequeue.GateReceiver(to, list, b.pending, b.sent, b.batch, now, last, p.Batch(), gap, perTodo, urgent,
			supervisequeue.Signal.Identity,
			func(g supervisequeue.Signal) (time.Time, time.Time, time.Time) {
				until := g.BatchUntil
				if g.BatchTo != to {
					until = time.Time{}
				}
				return g.At, until, b.todoTold[supervisionTodoToldKey(to, g.Todo)]
			},
			func(g supervisequeue.Signal) (bool, time.Time) {
				return g.BatchTo == to && g.RetrySave.IsZero() && !g.NotBeforePending(now), g.BatchUntil
			},
			func(cur, g supervisequeue.Signal, recipient string, until time.Time) supervisequeue.Signal {
				if (p.Enabled() || p.Interval() > 0) && g.DigestUrgency != "" {
					cur.DigestUrgency = g.DigestUrgency
				}
				cur.BatchTo, cur.BatchUntil = recipient, until
				return cur
			}, supervisequeue.MergeSignals)
		if len(list) > 0 {
			groups[to] = list
			out = append(out, to)
		} else {
			delete(groups, to)
		}
		b.mu.Unlock()
	}
	return out
}

// markPressing marks in list what its to-do makes urgent before conversation to's next round, which is at next.
func (s *Service) markPressing(list []supervisequeue.Signal, next time.Time) {
	loc := s.location(context.Background())
	taskSupervisionOf(s).MarkPriority(digestNotices(list), func(id string) bool {
		t, ok := s.book().Now(id)
		return ok && t.PressingBy(next, loc)
	})
}

// supervisionRoundWait is how long what waits in conversation to's queue stays there for the owner's follow-up interval.
func (s *Service) supervisionRoundWait(ctx context.Context, cfg Settings, to string, now time.Time) time.Duration {
	interval, rounds := s.supervisionDigestPolicy(ctx).For(to).Interval(), &s.supervise.rounds
	wait := rounds.Wait(to, now, interval)
	if wait <= 0 {
		return 0
	}
	v, _ := s.relays.ReadSignals(ctx)
	if !v.RoundWaits(to, func(g supervisequeue.Signal) bool {
		list := []supervisequeue.Signal{g}
		s.markPressing(list, now.Add(wait))
		return relay.WaitsForRound(list[0])
	},
		func(g supervisequeue.Signal) string { return s.digestTarget(ctx, cfg, g) }) {
		return 0
	}
	rounds.HoldQueued(to, interval)
	return wait
}

// syncSupervisionInterval applies another choice of how often to follow up to what waits, gathered or queued, at once.
func (s *Service) syncSupervisionInterval(ctx context.Context) {
	cfg := s.settings(ctx)
	s.rescheduleSupervision() // releases what is held under another interval
	if s.supervise.rounds.ReleaseQueued(s.supervisionDigestPolicy(ctx)) {
		v, _ := s.relays.ReadSignals(ctx)
		for _, to := range v.RoundsQueued() {
			s.relays.ArmDrain(s.directionMachine(ctx, cfg, to), to, 0)
		}
	}
}

func supervisionTodoToldKey(to, todo string) string { return to + "\x00" + todo }

func (s *Service) noteDigestRoutineTodos(to string, signals []supervisequeue.Signal, now time.Time, policy supervisionDigestPolicy) {
	if !policy.Enabled() || policy.TodoInterval() <= 0 {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.todoTold = supervisequeue.MarkRoutine(b.todoTold, signals, now, func(g supervisequeue.Signal) string {
		if g.Todo == "" || relay.DigestAtOnce(g) {
			return ""
		}
		return supervisionTodoToldKey(to, g.Todo)
	})
}
