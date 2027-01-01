package schedule

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// DirectionOverviewRoutines yields active or paused routines belonging to directionID for a direction overview.
func (c *Component) DirectionOverviewRoutines(loc *time.Location, private func(string) bool) func(context.Context, string, func(name, state, rule string, nextRun time.Time) bool) error {
	return func(ctx context.Context, directionID string, add func(name, state, rule string, nextRun time.Time) bool) error {
		tasks, runs, _, err := c.PeekSchedule(ctx)
		if err != nil {
			return err
		}
		origins, now := OriginSessions(runs), time.Now()
		for _, t := range tasks {
			if !directionwake.FollowupFromLeader(t.SessionID, origins[t.ID], directionID) || t.Done() || private(t.Space) || private(identity.SpaceAt(t.Cwd)) {
				continue
			}
			if t.Enabled && !t.NextRunActive(now, loc, false) {
				continue
			}
			state := "paused"
			var nextRun time.Time
			if t.Enabled {
				state = "active"
				nextRun = schedulebackoff.ClampNext(true, t.Next(now, loc), t.FailureBackoffUntil, now)
			}
			if !add(textfmt.Clip(cmp.Or(t.Title, t.ID), 160), state, RuleText(t, loc), nextRun) {
				break
			}
		}
		return nil
	}
}

// directionTaskPrompt builds a scheduled task's prompt, attaching the direction's unassigned to-dos when the task is
// recurring and its session is the direction's leader. The direction owner decides which to-dos are unassigned.
func (c *Component) directionTaskPrompt(ctx context.Context, t Task, due, now time.Time, loc *time.Location, manual, kb bool) string {
	if t.Repeat != RepeatOnce && c.direction.IsDirectionLeader(ctx, t.SessionID) {
		t.DirectionTodos = c.direction.UnassignedDirectionTodos(ctx, t.SessionID)
	}
	return TaskPrompt(t, due, now, loc, manual, kb, false)
}
