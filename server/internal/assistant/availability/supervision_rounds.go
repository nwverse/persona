package availability

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Supervision rounds (docs/assistant/assistant.md "Availability metrics"): how many were delivered, how many signals
// they told, how many of those joined a round that was already waiting, and how long signals waited. Counts and
// durations only: no text, and nothing that names a task.

// SupervisionRoundEvent: a supervision message reached its conversation. Detail: role (the supervisor* constants),
// signals, joined (those raised while the message was already queued, so they started no round of their own) and waits
// (by custody class, the seconds from each signal being raised to this delivery).
const SupervisionRoundEvent = "supervision_round"

// SupervisionRound records that a supervision message went into conversation to now: raised is when its signals were
// raised, by class, and queuedAt when it was first queued, zero when it went in directly.
func (c *Component) SupervisionRound(ctx context.Context, to string, raised map[string][]time.Time, queuedAt, now time.Time) {
	waits, signals, joined := map[string][]float64{}, 0, 0
	for class, times := range raised {
		for _, at := range times {
			if at.IsZero() {
				continue // raised by a manager that kept no time
			}
			signals++
			if !queuedAt.IsZero() && at.After(queuedAt) {
				joined++
			}
			waits[class] = append(waits[class], max(0, now.Sub(at).Seconds()))
		}
	}
	if signals > 0 {
		c.host.WorkEvent(c.host.ConversationMachine(ctx, to), to, SupervisionRoundEvent,
			map[string]any{"role": c.supervisorRole(ctx, to), "signals": signals, "joined": joined, "waits": waits})
	}
}

type supervisionRounds struct {
	// RecordedSince: the first round of the period that was recorded, absent when none was: a period from before the
	// metric has no number, which is not zero rounds.
	RecordedSince *time.Time `json:"recorded_since,omitempty"`
	// ByRole: main, background, leader or conversation.
	ByRole map[string]supervisionRoundStats `json:"by_role"`
}

type supervisionRoundStats struct {
	Rounds int `json:"rounds"`
	// Signals told in them, and Joined: those that joined a round already waiting instead of starting one.
	Signals int `json:"signals"`
	Joined  int `json:"joined"`
	// Wait: by custody class (return, decision, notice), from a signal being raised to its delivery.
	Wait map[string]waitStats `json:"wait"`
}

// summarizeSupervisionRounds reads them out of the events since since, oldest first.
func summarizeSupervisionRounds(since time.Time, events []db.WorkEvent) supervisionRounds {
	out := supervisionRounds{ByRole: map[string]supervisionRoundStats{}}
	waits := map[[2]string][]float64{}
	for _, e := range events {
		if e.Kind != SupervisionRoundEvent || e.At.Before(since) {
			continue
		}
		if out.RecordedSince == nil {
			at := e.At
			out.RecordedSince = &at
		}
		role, _ := e.Detail["role"].(string)
		role = cmp.Or(role, SupervisorOther)
		r := out.ByRole[role]
		r.Rounds++
		r.Signals += count(e.Detail["signals"])
		r.Joined += count(e.Detail["joined"])
		out.ByRole[role] = r
		byClass, _ := e.Detail["waits"].(map[string]any)
		for class, list := range byClass {
			seconds, _ := list.([]any)
			for _, s := range seconds {
				if v, ok := s.(float64); ok {
					waits[[2]string{role, class}] = append(waits[[2]string{role, class}], v)
				}
			}
		}
	}
	for role, r := range out.ByRole {
		r.Wait = map[string]waitStats{}
		for k, v := range waits {
			if k[0] == role {
				r.Wait[k[1]] = waitsOf(v)
			}
		}
		out.ByRole[role] = r
	}
	return out
}

// count is a number of an event's detail as the store returns it.
func count(v any) int {
	n, _ := v.(float64)
	return int(n)
}
