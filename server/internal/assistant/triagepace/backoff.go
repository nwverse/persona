package triagepace

import (
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// The backoffs of failed asks. Admission: a new item the hub holds back because the model failed on it and it has no
// rule tier to stand in is asked again in the next collection round once (a blip passes unnoticed), then AdmitLeast
// later, doubling up to AdmitMost, instead of every round. Routing: an external routing event that failed is tried
// again RouteLeast later, doubling up to RouteMost, each stage of its route on its own run.
const (
	AdmitLeast = time.Minute
	AdmitMost  = 30 * time.Minute
	RouteLeast = time.Minute
	RouteMost  = 30 * time.Minute
)

// The rule-tiered items (a rule tier stands in while the model failed on them, RuleOf) are asked again on the first
// pass after the model answers anything, else RuledLeast after the last failure, the wait doubling with each pass
// whose retries got no answer, up to RuledMost: a model that keeps failing (a removed model answers 404 to every call)
// costs at most PerPass calls that often, besides the new items each round asks about once. PerPass is also how many
// stale items (sorted under older criteria) one triage pass sorts again.
const (
	RuledLeast = 10 * time.Minute
	RuledMost  = 2 * time.Hour
	PerPass    = 8
)

// Backoff is the wait after fails failures in a row (one or more): least after the first, doubling with each, at most
// most. jitter in [0, 1) spreads it over a tenth either way (0.5 is none); at the cap it spreads it over the tenth
// below most, so the retries of failures that came together do not all land on the cap together.
func Backoff(fails int, least, most time.Duration, jitter float64) time.Duration {
	wait := least
	for n := 1; n < fails && wait < most; n++ {
		wait *= 2
	}
	if wait >= most {
		return most - time.Duration(jitter*0.1*float64(most))
	}
	return min(wait+time.Duration((jitter-0.5)*0.2*float64(wait)), most)
}

// AdmitHeld says whether held-back new item id still waits out the backoff of its failed asks at now, with the last
// failure's state and words, which the hub keeps showing for it (GET /api/v1/inbox triage) meanwhile.
func (b *Book) AdmitHeld(id string, now time.Time) (state, why string, held bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h, ok := b.held.get(id)
	if !ok || !now.Before(h.until) {
		return "", "", false
	}
	return h.state, h.why, true
}

// Admitted records how asking the model about new item id went at now: asked says the model was called, seen is the
// conversation it was given. An answer (state "") ends its backoff and is the item's first sort (Sorted); a failed or
// slow call (inboxcontext.TriageFailed, TriageTimeout) is asked again the next round the first time in a row, then
// waits AdmitLeast, doubling up to AdmitMost. Anything that made no call (the item was held by its backoff, no model,
// a held connection) changes nothing.
func (b *Book) Admitted(id, state, why, seen string, asked bool, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case !asked:
	case state == "":
		b.held.del(id)
		b.sorts.put(id, sorting{at: now, lines: hashLines(seen)})
	case state == inboxcontext.TriageFailed || state == inboxcontext.TriageTimeout:
		h, _ := b.held.get(id)
		h = fail(h, now, AdmitMost, "", state, why)
		h.until = now // the first failure in a row: the next round asks again
		if h.fails > 1 {
			h.until = now.Add(Backoff(h.fails-1, AdmitLeast, AdmitMost, b.draw()))
		}
		b.held.put(id, h)
	}
}

// RouteRetry is when external routing event key is tried again after it failed at now in stage (selection, watch,
// triage, plan, deliver) with err: RouteLeast after the first failure in a row of that stage, doubling up to
// RouteMost. A failure in another stage than the last one starts a run of its own, and a call the model never got (no
// model set up, a held connection) waits RouteLeast without counting.
func (b *Book) RouteRetry(key, stage string, err error, now time.Time) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ai.IsNotConfigured(err) || ai.IsPaused(err) {
		return now.Add(RouteLeast)
	}
	h, _ := b.routed.get(key)
	h = fail(h, now, RouteMost, stage, "", "")
	h.until = now.Add(Backoff(h.fails, RouteLeast, RouteMost, b.draw()))
	b.routed.put(key, h)
	return h.until
}

// RouteDone records that stage of external routing event key went through: a later failure of that stage starts
// again from RouteLeast.
func (b *Book) RouteDone(key, stage string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h, ok := b.routed.get(key); ok && h.stage == stage {
		b.routed.del(key)
	}
}

// fail is h after one more failure at now in stage, whose wait the caller sets. A run whose last wait ended more than
// most ago, or whose failures were in another stage, is over: this failure is the first of a new one.
func fail(h hold, now time.Time, most time.Duration, stage, state, why string) hold {
	if h.stage != stage || !h.until.IsZero() && now.Sub(h.until) > most {
		h = hold{}
	}
	h.fails++
	h.stage, h.state, h.why = stage, state, why
	return h
}

// RuledAnswered says the model answered: the rule-tiered items' turn is the next pass.
func (b *Book) RuledAnswered() {
	b.mu.Lock()
	b.ruled = hold{}
	b.mu.Unlock()
}

// DeferRuled puts the rule-tiered items' next retry at least RuledLeast after a failure at now.
func (b *Book) DeferRuled(now time.Time) {
	b.mu.Lock()
	if at := now.Add(RuledLeast); at.After(b.ruled.until) {
		b.ruled.until = at
	}
	b.mu.Unlock()
}

// RuledDue is the rule-tiered items one pass asks the model about again: none before their backoff is over, else the
// newest PerPass by updatedAt; the next ones wait twice as long as these did, unless the model answers meanwhile.
func RuledDue[T any](b *Book, ruled []T, now time.Time, updatedAt func(T) time.Time) []T {
	b.mu.Lock()
	defer b.mu.Unlock()
	var batch []T
	batch, b.ruled.fails, b.ruled.until = inboxcontext.RuledDueBatch(ruled, now, b.ruled.until, b.ruled.fails, RuledLeast,
		RuledMost, PerPass, updatedAt)
	return batch
}

// RuledWait is how long the rule-tiered items still wait at now (zero or less: the next pass retries them), and how
// many passes in a row their retries got no answer.
func (b *Book) RuledWait(now time.Time) (time.Duration, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ruled.until.Sub(now), b.ruled.fails
}

// EndRuledWait lets the next pass retry the rule-tiered items now; the count of failed passes stays.
func (b *Book) EndRuledWait() {
	b.mu.Lock()
	b.ruled.until = time.Time{}
	b.mu.Unlock()
}
