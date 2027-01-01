package availability

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The front lane (#52083, docs/assistant/assistant.md "Front lane"): who took a message the owner sent while the main
// conversation worked, or in shadow would have. In shadow nothing follows from it, and the message goes where it always
// did.

// The front lane's events: detail state (the wait states), outcome and by (modapi.OwnerMessageRoute) and ms. No text,
// and no lead.
const (
	FrontLaneEvent       = "front_lane"
	FrontLaneShadowEvent = "front_lane_shadow"
)

// FrontLaneWithin is how long a decision may take before the message counts as the main conversation's.
const FrontLaneWithin = 2 * time.Second

// ShadowFrontLane asks decide about the owner's message id, once, when r's conversation is at work. It returns at
// once: the message is not held for the answer.
func (c *Component) ShadowFrontLane(r assistantwire.SessionRef, id string, decide func(context.Context) modapi.OwnerMessageRoute) {
	state := c.stateNow(r)
	if state == WaitIdle || !c.book.firstShadow(id, time.Now()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(c.host.RunCtx(), FrontLaneWithin)
		defer cancel()
		start := time.Now()
		route := decide(ctx)
		c.frontLaneEvent(r, FrontLaneShadowEvent, state, route.Counted(), route.By, time.Since(start))
	}()
}

// FrontLane is what the front lane of r's conversation needs here: what the conversation is doing and whether that is
// work, and the count of a decision that was acted on.
func (c *Component) FrontLane(r assistantwire.SessionRef) (state func() (string, bool), decided func(state, outcome, by string, took time.Duration)) {
	return func() (string, bool) {
			state := c.stateNow(r)
			return state, state != WaitIdle
		}, func(state, outcome, by string, took time.Duration) {
			c.frontLaneEvent(r, FrontLaneEvent, state, outcome, by, took)
		}
}

func (c *Component) frontLaneEvent(r assistantwire.SessionRef, kind, state, outcome, by string, took time.Duration) {
	c.host.WorkEvent(r.MachineID, r.SessionID, kind, map[string]any{"state": state, "outcome": outcome, "by": by, "ms": took.Milliseconds()})
}

// firstShadow says whether the front lane was not asked about message id yet: a retry sends the same one again.
func (b *waitBook) firstShadow(id string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.shadowed == nil {
		b.shadowed = map[string]time.Time{}
	}
	for old, at := range b.shadowed {
		if now.Sub(at) >= availSentKeep {
			delete(b.shadowed, old)
		}
	}
	if _, seen := b.shadowed[id]; seen {
		return false
	}
	b.shadowed[id] = now
	return true
}

type frontLaneCounts struct {
	// RecordedSince: the first decision counted.
	RecordedSince time.Time `json:"recorded_since"`
	// Outcomes: by what the conversation was doing, then answer, route, steer, main or split.
	Outcomes map[string]map[string]int `json:"outcomes"`
	// By: what decided (a lead's name, the model, or why it fell back to the main conversation).
	By map[string]int `json:"by"`
	// Decide: how long the decisions took.
	Decide waitStats `json:"decide"`
}

// summarizeFrontLane reads the events of kind since since, oldest first; nil when there are none.
func summarizeFrontLane(kind string, since time.Time, events []db.WorkEvent) *frontLaneCounts {
	var out *frontLaneCounts
	var took []float64
	for _, e := range events {
		if e.Kind != kind || e.At.Before(since) {
			continue
		}
		if out == nil {
			out = &frontLaneCounts{RecordedSince: e.At, Outcomes: map[string]map[string]int{}, By: map[string]int{}}
		}
		state, _ := e.Detail["state"].(string)
		outcome, _ := e.Detail["outcome"].(string)
		by, _ := e.Detail["by"].(string)
		ms, _ := e.Detail["ms"].(float64)
		state, outcome = cmp.Or(state, waitUnknownRound), cmp.Or(outcome, modapi.OwnerMessageMain)
		if out.Outcomes[state] == nil {
			out.Outcomes[state] = map[string]int{}
		}
		out.Outcomes[state][outcome]++
		out.By[by]++
		took = append(took, ms/1000)
	}
	if out != nil {
		out.Decide = waitsOf(took)
	}
	return out
}
