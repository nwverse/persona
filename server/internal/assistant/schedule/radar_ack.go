package schedule

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule/radarview"
)

// RadarHeldTaskIDs reports routines deliberately waiting for their owner's conversation to become idle.
func (c *Component) RadarHeldTaskIDs() map[string]bool {
	now := c.scheduleNow()
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	out := make(map[string]bool)
	for id, until := range c.sched.held {
		if until.After(now) {
			out[id] = true
		}
	}
	return out
}

// ackRadarAlert explicitly clears the task's current alert of one kind. Only its responsible supervisor may do so;
// the actor, time and displayed occurrence stay on the task for audit. Occurrences after the acknowledgement still
// raise a new alert.
func (s *Component) ackRadarAlert(ctx context.Context, self, taskID, alertID, note string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return "", errors.New("ack_alert requires the routine id")
	}
	kind, occurrence, ok := radarview.ParseAlertID(alertID)
	if !ok {
		return "", errors.New("ack_alert must be the alert_id shown in the radar row")
	}
	now := s.scheduleNow()
	if occurrence.After(now.Add(5 * time.Minute)) {
		return "", errors.New("ack_alert occurrence is in the future")
	}
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return "", err
	}
	index := sc.IndexLocked(taskID)
	if index < 0 {
		sc.Mu.Unlock()
		return "", errTaskNotFound
	}
	if target, ok := s.host.ScheduleFailureTarget(ctx, sc.Tasks[index]); !ok || target == "" || target != self {
		sc.Mu.Unlock()
		return "", errors.New("only the supervisor responsible for this routine may acknowledge its alert")
	}
	tasks := cloneTasks(sc.Tasks)
	ack := radarview.NewAck(occurrence, now, self, note)
	if kind == RadarAlertMissed {
		tasks[index].RadarMissedAck = ack
	} else {
		tasks[index].RadarFailureAck = ack
	}
	if err := s.SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		return "", err
	}
	sc.Mu.Unlock()
	s.BroadcastSchedule()
	return "The current radar alert is acknowledged and cleared. A later occurrence can still alert.", nil
}
