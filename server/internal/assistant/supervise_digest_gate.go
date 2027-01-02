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
func (s *Service) gateDigestBatchesForPolicy(ctx context.Context, order []string, groups map[string][]supervisequeue.Signal, now time.Time, p supervisionDigestPolicy, cooldown time.Duration) []string {
	if !p.Enabled && p.Batch <= 0 && cooldown <= 0 {
		return order
	}
	var out []string
	b := &s.supervise
	for _, to := range order {
		list := groups[to]
		urgent := slices.ContainsFunc(list, func(g supervisequeue.Signal) bool { return relay.SignalClass(g).AtOnce() })
		if p.Enabled {
			urgent, list = s.supervisionDigestMustWake(ctx, list)
		}
		b.mu.Lock()
		b.init()
		gap := cooldown
		if p.Enabled {
			gap = p.TodoInterval
		}
		list = supervisequeue.GateReceiver(to, list, b.pending, b.sent, b.batch, now, b.told[to], p.Batch, gap, p.Enabled, urgent,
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
				if p.Enabled && g.DigestUrgency != "" {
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
