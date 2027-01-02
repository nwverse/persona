package agy

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/proto"
)

// CanClassifyBackgroundWait requires a finished turn and an inventory below the
// cap. At the cap, the row could omit other active work.
func CanClassifyBackgroundWait(s *proto.Session) bool {
	return !s.Starting && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) &&
		len(s.Background) < BackgroundMaxRunning
}

// MarkScheduledBackgroundWaits applies the wait verdict to fully assembled
// Antigravity rows. Its schedule tool emits Monitors with a timer or cron wake.
func MarkScheduledBackgroundWaits(rows []proto.Session, now time.Time) {
	for i := range rows {
		s := &rows[i]
		if s.Agent == AgentName && waitingOnSchedule(s, now) {
			s.BackgroundWaiting, s.BackgroundStalledSince = true, 0
		}
	}
}

func waitingOnSchedule(s *proto.Session, now time.Time) bool {
	if len(s.Background) == 0 || !CanClassifyBackgroundWait(s) || s.PendingInteractions > 0 || s.Compaction.Running() ||
		slices.ContainsFunc(s.Subagents, func(a proto.Subagent) bool { return a.Running }) ||
		slices.ContainsFunc(s.Workflows, func(w proto.Workflow) bool { return w.Running || w.Status == proto.WorkflowRunning }) {
		return false
	}
	latest := s.UpdatedAt
	if s.ActivityAt != nil && s.ActivityAt.After(latest) {
		latest = *s.ActivityAt
	}
	waiting := false
	for task := range s.BlockingBackground() {
		if task.Kind != proto.BackgroundTaskKindMonitor || task.Command != "" || task.Status != "" || task.EndedAt != nil {
			return false
		}
		after := latest
		if task.StartedAt.After(after) {
			after = task.StartedAt
		}
		wake, _ := cronrule.MonitorWake(task.Description, task.StartedAt, task.ExpiresAt, after, now.Location())
		if !wake.After(now) {
			return false
		}
		waiting = true
	}
	return waiting
}
