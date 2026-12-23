package availability

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// SetupCountEvents counts matching resumed-hand and judged-done review rework events in [since, now),
// exiting immediately if ctx is canceled or expired.
func SetupCountEvents(
	ctx context.Context,
	events []db.WorkEvent,
	since, now time.Time,
	handIDs map[string]string,
	reviewEvent, reviewID string,
) map[string]int {
	out := map[string]int{}
	for _, e := range events {
		if ctx != nil && ctx.Err() != nil {
			return out
		}
		if e.At.Before(since) || !e.At.Before(now) {
			continue
		}
		switch e.Kind {
		case "resumed":
			if hand, _ := e.Detail["hand"].(string); handIDs[hand] != "" {
				out[handIDs[hand]]++
			}
		case reviewEvent:
			if judged, _ := e.Detail["judged_done"].(bool); judged {
				out[reviewID]++
			}
		}
	}
	return out
}

// MemoizeConversationBool caches boolean lookups keyed by conversation ID within a single scan so
// repeated policy checks for the same conversation evaluate fn once.
func MemoizeConversationBool(fn func(string) bool) func(string) bool {
	if fn == nil {
		return nil
	}
	seen := map[string]bool{}
	return func(conversation string) bool {
		if v, ok := seen[conversation]; ok {
			return v
		}
		v := fn(conversation)
		seen[conversation] = v
		return v
	}
}

// SetupCountPlans counts started plans in the active window whose startable kinds were all
// previously owner-started, never dismissed, and not already covered by trust settings.
// Per-conversation health checks are memoized and scanning stops immediately when ctx ends.
func SetupCountPlans[P any](
	ctx context.Context,
	plans []P,
	dismissedKinds func(P) []string,
	startedPlan func(P) (conversation string, createdAt time.Time, kinds []string, ok bool),
	health func(string) bool,
	covered func(string) bool,
	in func(time.Time) bool,
) int {
	dismissed := map[string]bool{}
	for _, p := range plans {
		if ctx != nil && ctx.Err() != nil {
			return 0
		}
		for _, k := range dismissedKinds(p) {
			dismissed[k] = true
		}
	}
	health = MemoizeConversationBool(health)
	started := map[string]bool{}
	count := 0
	for _, p := range plans {
		if ctx != nil && ctx.Err() != nil {
			return count
		}
		conv, createdAt, kinds, ok := startedPlan(p)
		if !ok || len(kinds) == 0 || (health != nil && health(conv)) {
			continue
		}
		repeat := true
		for _, k := range kinds {
			if !started[k] || dismissed[k] || (covered != nil && covered(k)) {
				repeat = false
				break
			}
		}
		if repeat && in(createdAt) {
			count++
		}
		for _, k := range kinds {
			started[k] = true
		}
	}
	return count
}
