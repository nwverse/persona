package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"slices"
	"time"
)

// Classify before taking the book lock. An urgent group can bypass
// batching, while exact floors and writes still in flight remain binding.
func (s *Service) gateDigestBatchesForPolicy(ctx context.Context, order []string, groups map[string][]supervisequeue.Signal, now time.Time, p supervisionDigestPolicy, cooldown time.Duration) []string {
	if !p.Enabled && p.Batch <= 0 && p.Interval <= 0 && cooldown <= 0 {
		return order
	}
	var out []string
	b := &s.supervise
	for _, to := range order {
		list := groups[to]
		urgent := slices.ContainsFunc(list, func(g supervisequeue.Signal) bool { return relay.SignalClass(g).AtOnce() })
		if p.Interval > 0 {
			urgent, list = s.supervisionRoundMustGo(to, list, now.Add(p.Interval))
		} else if p.Enabled {
			urgent, list = s.supervisionDigestMustWake(ctx, list)
		}
		b.mu.Lock()
		b.init()
		gap, last, perTodo := cooldown, b.told[to], p.Enabled
		if p.Interval > 0 {
			// The deadline follows the last round, which may have reached the conversation long after it was accepted.
			gap, last, perTodo = p.Interval, b.rounds.Last(to, last), false
			delete(b.batch, to)
		} else if p.Enabled {
			gap = p.TodoInterval
		}
		list = supervisequeue.GateReceiver(to, list, b.pending, b.sent, b.batch, now, last, p.Batch, gap, perTodo, urgent,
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
				if (p.Enabled || p.Interval > 0) && g.DigestUrgency != "" {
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

// supervisionRoundMustGo reports whether conversation to's next round goes now although the owner's interval has not
// passed, and list with what is urgent by its to-do marked: due before soon, or a high priority. A round that already waits
// for its turn also takes in what is new, so that it does not become two.
func (s *Service) supervisionRoundMustGo(to string, list []supervisequeue.Signal, soon time.Time) (bool, []supervisequeue.Signal) {
	list = slices.Clone(list)
	taskSupervisionOf(s).MarkPriority(digestNotices(list), soon)
	return !relay.AllWaitForRound(list) || len(s.queuedDigestSignals(to)) > 0, list
}

// supervisionRoundWait is how long what waits in conversation to's queue stays there for the owner's interval: until it
// has passed since the last round reached it, and not at all with something in it that cannot wait.
func (s *Service) supervisionRoundWait(ctx context.Context, cfg Settings, to string, now time.Time) time.Duration {
	interval := supervisionDigestPolicyOf(cfg).Interval
	if interval <= 0 {
		return 0
	}
	b := &s.supervise
	b.mu.Lock()
	wait := b.rounds.Wait(to, now, interval)
	b.mu.Unlock()
	if wait <= 0 {
		return 0
	}
	v, _ := s.relays.ReadSignals(ctx)
	for _, msg := range v.Queues[to] {
		if msg.Tool != relay.SuperviseTool {
			continue
		}
		signals, ok := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
		taskSupervisionOf(s).MarkPriority(digestNotices(signals), now.Add(wait))
		if !ok || !relay.AllWaitForRound(signals) {
			return 0
		}
	}
	return wait
}

// supervisionRoundStarted notes that a supervision message reached conversation to now.
func (s *Service) supervisionRoundStarted(to string, now time.Time) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rounds.Start(to, now)
}

// syncSupervisionInterval applies another choice of how often to follow up to what waits, gathered or queued, at once.
func (s *Service) syncSupervisionInterval(ctx context.Context) {
	cfg, b := s.settings(ctx), &s.supervise
	b.mu.Lock()
	changed := b.rounds.Space(supervisionDigestPolicyOf(cfg).Interval)
	if changed {
		b.releaseBatchesLocked()
		if len(b.pending) > 0 {
			s.scheduleDigestLocked(time.Now())
		}
	}
	b.mu.Unlock()
	if !changed {
		return
	}
	v, _ := s.relays.ReadSignals(ctx)
	for to, queue := range v.Queues {
		if slices.ContainsFunc(queue, func(m relay.Message) bool { return m.Tool == relay.SuperviseTool }) {
			s.relays.ArmDrain(s.directionMachine(ctx, cfg, to), to, 0)
		}
	}
}

func supervisionTodoToldKey(to, todo string) string { return to + "\x00" + todo }

func (s *Service) noteDigestRoutineTodos(to string, signals []supervisequeue.Signal, now time.Time, policy supervisionDigestPolicy) {
	if !policy.Enabled || policy.TodoInterval <= 0 {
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
