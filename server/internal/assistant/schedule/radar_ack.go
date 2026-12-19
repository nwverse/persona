package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule/radarview"
)

// ackRadarAlert explicitly clears the task's current alert of one kind. Only its responsible supervisor may do so;
// the actor, time and displayed occurrence stay on the task for audit. Later occurrences stay visible because
// radarview compares against AlertAt, not the wall-clock acknowledgement time.
func (s *Component) ackRadarAlert(ctx context.Context, self string, args json.RawMessage) (string, error) {
	req, err := radarview.ParseAckArgs(args)
	if err != nil {
		return "", err
	}
	now := s.scheduleNow()
	if req.Occurrence.After(now.Add(5 * time.Minute)) {
		return "", errors.New("ack_alert occurrence is in the future")
	}
	callerSpace, _ := s.host.SelfSpace(ctx, self)
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return "", err
	}
	index := sc.IndexLocked(req.TaskID)
	if index < 0 {
		sc.Mu.Unlock()
		return "", errTaskNotFound
	}
	task := sc.Tasks[index]
	if s.host.CrossSpaceDenied(ctx, callerSpace, task.Space) {
		sc.Mu.Unlock()
		return "", errors.New("this routine belongs to another space")
	}
	if target, ok := s.host.ScheduleFailureTarget(ctx, task); !ok || target == "" || target != self {
		sc.Mu.Unlock()
		return "", errors.New("only the supervisor responsible for this routine may acknowledge its alert")
	}
	tasks := cloneTasks(sc.Tasks)
	ack := radarview.NewAck(req.Occurrence, now, self, req.Note)
	if req.Kind == RadarAlertMissed {
		tasks[index].RadarMissedAck = ack
	} else {
		tasks[index].RadarFailureAck = ack
	}
	if err := s.SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		return "", err
	}
	sc.Mu.Unlock()
	s.host.SnapshotOld()
	s.BroadcastSchedule()
	return "The current radar alert is acknowledged and cleared. A later occurrence can still alert.", nil
}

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
