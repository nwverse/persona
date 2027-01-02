package supervisequeue

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPlanPendingReviewNudgeInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		since := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC).
			Add(time.Duration(rapid.IntRange(0, 10_000).Draw(rt, "sinceSec")) * time.Second)
		slaHours := rapid.SampledFrom([]int{0, 12, 24, 48}).Draw(rt, "slaHours")
		mainConv := rapid.SampledFrom([]string{"conv_main", "conv_root"}).Draw(rt, "mainConv")
		supervisorIsMain := rapid.Bool().Draw(rt, "supervisorIsMain")
		supervisor := mainConv
		if !supervisorIsMain {
			supervisor = rapid.SampledFrom([]string{"conv_lead", "conv_bg", "leader:m1:s1"}).Draw(rt, "supervisor")
		}

		// Sample a monotonic sequence of watch ticks from 0 to 96h after pending_since.
		nTicks := rapid.IntRange(2, 16).Draw(rt, "nTicks")
		offsets := make([]time.Duration, nTicks)
		for i := range nTicks {
			offsets[i] = time.Duration(rapid.IntRange(0, 96*60).Draw(rt, "tickMin")) * time.Minute
		}
		slices.Sort(offsets)

		seenKeys := map[string]Signal{}
		var keyOrder []string
		for _, off := range offsets {
			now := since.Add(off)
			sig, ok := PlanPendingReviewNudge("todo_1", since, now, slaHours, mainConv, supervisor)

			if slaHours <= 0 {
				if ok {
					rt.Fatalf("sla=0 emitted signal at offset=%v: %+v", off, sig)
				}
				continue
			}

			sla := time.Duration(slaHours) * time.Hour
			nudgeAfter := min(PendingReviewNudgeAfter, sla/2)

			if off < nudgeAfter {
				if ok {
					rt.Fatalf("emitted before 2h nudge threshold (off=%v < %v): %+v", off, nudgeAfter, sig)
				}
				continue
			}
			if !ok {
				rt.Fatalf("expected signal at off=%v (sla=%v, supervisorIsMain=%v)", off, sla, supervisorIsMain)
			}
			if sig.Kind != SigReviewNudge || sig.Todo != "todo_1" || sig.Key == "" {
				rt.Fatalf("invalid signal shape: %+v", sig)
			}
			if sig.Minutes != int(off.Minutes()) {
				rt.Fatalf("minutes = %d, want %d", sig.Minutes, int(off.Minutes()))
			}

			switch {
			case off < sla:
				if sig.PendingReviewMain() || sig.To != "" || sig.Recipient != "" {
					rt.Fatalf("supervisor light nudge at off=%v (< %v) must not force main routing: %+v", off, sla, sig)
				}
				if sig.Key != PendingReviewNudgeKey(since) {
					rt.Fatalf("supervisor key = %q, want %q", sig.Key, PendingReviewNudgeKey(since))
				}
			case supervisorIsMain:
				if sig.PendingReviewMain() || sig.To != "" {
					rt.Fatalf("supervisor==main at off=%v must reuse normal nudge slot: %+v", off, sig)
				}
				if sig.Key != PendingReviewNudgeKey(since) {
					rt.Fatalf("supervisor==main key = %q, want same %q so main is reminded once", sig.Key, PendingReviewNudgeKey(since))
				}
			default:
				if !sig.PendingReviewMain() || sig.To != mainConv || sig.Recipient != supervisor {
					rt.Fatalf("main SLA reminder at off=%v (>= %v) wrong route: %+v", off, sla, sig)
				}
				if sig.Key != PendingReviewMainNudgeKey(since) {
					rt.Fatalf("main SLA key = %q, want %q", sig.Key, PendingReviewMainNudgeKey(since))
				}
				if sig.Key == PendingReviewNudgeKey(since) {
					rt.Fatalf("main SLA key must be distinct from supervisor 2h nudge key")
				}
			}

			if _, exists := seenKeys[sig.Key]; !exists {
				seenKeys[sig.Key] = sig
				keyOrder = append(keyOrder, sig.Key)
			}
		}

		// Cardinality bound across arbitrary repeated watch ticks in one round:
		//   - SLA=0: 0 reminders
		//   - supervisor == main: at most 1 distinct dedup key (reminded once total)
		//   - supervisor != main: at most 2 distinct dedup keys (1 supervisor nudge + 1 main reminder)
		switch {
		case slaHours <= 0:
			if len(seenKeys) != 0 {
				rt.Fatalf("sla=0 produced %d keys: %v", len(seenKeys), keyOrder)
			}
		case supervisorIsMain:
			if len(seenKeys) > 1 {
				rt.Fatalf("supervisor==main produced %d distinct keys (%v), want <= 1", len(seenKeys), keyOrder)
			}
		default:
			if len(seenKeys) > 2 {
				rt.Fatalf("supervisor!=main produced %d distinct keys (%v), want <= 2", len(seenKeys), keyOrder)
			}
		}

		// Distinct review rounds must produce distinct dedup keys.
		later := since.Add(time.Minute)
		if PendingReviewNudgeKey(since) == PendingReviewNudgeKey(later) ||
			PendingReviewMainNudgeKey(since) == PendingReviewMainNudgeKey(later) {
			rt.Fatalf("distinct rounds collided on dedup key")
		}
	})
}
