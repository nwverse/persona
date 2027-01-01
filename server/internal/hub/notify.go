package hub

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/hub/push"
)

// When a "finished" push is worth sending (docs/server/server.md "Push policy"). Borrowed from Ovis (github.com/devswha/ovis,
// server/push.ts, MIT): a push is for someone away from the computer, so
//   - wait a while after the turn ends; if the agent resumes, or the user looks at it (herdr idle, or opened in the
//     app), nothing is sent;
//   - only turns that took a while are worth it ("long"); a quick answer is read where it was asked;
//   - background tasks and subagents still running mean the work is not done: hold, and push once when the turn that
//     follows their reports ends.
// Each device picks what it wants (NotifyPrefs); the timings are hub.json "notify".

// NotifyConfig is hub.json "notify". Zero values fall back to the defaults.
type NotifyConfig struct {
	// DoneDelaySeconds: how long a finished agent must stay finished (and unseen) before the push. Default 60.
	DoneDelaySeconds int `json:"done_delay_seconds,omitempty"`
	// LongTurnSeconds: turns at least this long count as "long" (NotifyPrefs.Done = "long"). Default 60.
	LongTurnSeconds int `json:"long_turn_seconds,omitempty"`
	// BackgroundHoldMinutes: give up on a turn whose background work has not finished after this long. Default 120.
	BackgroundHoldMinutes int `json:"background_hold_minutes,omitempty"`
	// LiveMetricsSeconds: the least time between two Live Activity pushes to a device when only the numbers it shows
	// (TPM, today's tokens, load…) changed. Default 60; state changes are not held back (docs/apple/live-activity.md).
	LiveMetricsSeconds int `json:"live_metrics_seconds,omitempty"`
}

func (c NotifyConfig) doneDelay() time.Duration { return secondsOr(c.DoneDelaySeconds, 60) }
func (c NotifyConfig) longTurn() time.Duration  { return secondsOr(c.LongTurnSeconds, 60) }
func (c NotifyConfig) liveMetrics() time.Duration {
	return secondsOr(c.LiveMetricsSeconds, 60)
}
func (c NotifyConfig) backgroundHold() time.Duration {
	if c.BackgroundHoldMinutes > 0 {
		return time.Duration(c.BackgroundHoldMinutes) * time.Minute
	}
	return 120 * time.Minute
}

func secondsOr(n, def int) time.Duration {
	if n > 0 {
		return time.Duration(n) * time.Second
	}
	return time.Duration(def) * time.Second
}

// rosterManagers is ids (trimmed) without those the roster does not have, from one read of the roster bounded like a
// device row write; when the roster can't answer (its database not answering) every id stays.
func (h *Hub) rosterManagers(ctx context.Context, ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && len(id) <= 64 {
			out = append(out, id)
		}
	}
	known := map[string]bool{assistantwire.AssistantID: true}
	if s := h.managerStore(); s != nil && len(out) > 0 {
		ctx, cancel := context.WithTimeout(ctx, push.DeviceStoreTimeout)
		defer cancel()
		idents, err := h.busIdentities(ctx, s)
		if err != nil {
			return out
		}
		for _, b := range idents {
			if b.Role == bus.RoleManager {
				known[b.ID] = true
			}
		}
	}
	// connected now: as rosterHas, a manager on the bus is the roster's even before the read sees it
	return slices.DeleteFunc(out, func(id string) bool { return !known[id] && h.busConnOf(id) == nil })
}
