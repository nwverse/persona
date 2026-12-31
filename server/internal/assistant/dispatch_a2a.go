package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/dispatchlimit"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/proto"
)

// The settings book contains dispatches created before A2A. New dispatches
// retain the same start method and task card, and are tracked by the A2A row.
func (s *Service) dispatchTasks(ctx context.Context, ref a2ahop.Ref) ([]dispatchTask, bool, error) {
	tasks := s.dispatched(ctx)
	st, err := s.a2aHop.A2AStore()
	if err != nil {
		return tasks, false, nil
	}
	cfg := s.a2aHop.A2AConfig(ctx)
	if !s.a2aHop.A2AToolAllowed(ctx, cfg, ref) {
		return tasks, false, nil
	}
	caller := a2aSessionCaller(ref)
	rows, err := st.A2ADispatches(ctx, caller.Owner, ref.Machine, ref.Session, time.Now().Add(-dispatchKeep))
	if err != nil {
		return nil, false, err
	}
	child := false
	for _, row := range rows {
		task, err := a2ahop.DecodeA2A(&row, nil)
		if err != nil {
			return nil, false, err
		}
		if task.Launch == nil {
			continue
		}
		if task.Target() == ref {
			child = true
		}
		if task.Owner == caller.Owner && s.a2aHop.A2ATaskVisible(ctx, cfg, caller, task) {
			tasks = append(tasks, dispatchTask{FromMachine: ref.Machine, FromSession: ref.Session, Machine: task.TargetMachine,
				Session: task.TargetSession, Cwd: cmp.Or(task.Launch.Worktree, task.Launch.CWD), Title: task.Launch.Title, At: task.Created, a2a: task})
		}
	}
	return tasks, child, nil
}

type dispatchA2AStart = a2ahop.DispatchStart

// admitDispatchA2A delegates dispatch_start deduplication, capacity/stop-loss/budget admission,
// and atomic A2A task creation to the single a2ahop engine admission boundary.
func (s *Service) admitDispatchA2A(ctx context.Context, from a2ahop.Ref, target, requestID, prompt string, launch a2ahop.Launch, now time.Time, refused error, surface string) (*dispatchA2AStart, bool, error) {
	return s.a2aHop.AdmitDispatch(ctx, from, target, requestID, prompt, launch, now, refused, surface)
}

func (s *Service) checkDispatchCapacity(ctx context.Context, from a2ahop.Ref, now time.Time, surface string) error {
	tasks, child, err := s.dispatchTasks(ctx, from)
	if err != nil {
		return err
	}
	limit, _ := s.dispatchLimit(ctx)
	active := 0
	for _, task := range tasks {
		child = child || task.Machine == from.Machine && task.Session == from.Session
		if task.FromMachine != from.Machine || task.FromSession != from.Session {
			continue
		}
		if task.a2a != nil && !relaypriority.A2ATerminal(task.a2a.State) || task.a2a == nil && s.dispatchWorking(ctx, task, now) {
			active++
		}
	}
	if child {
		return errors.New("you are a task another agent handed to this computer: do the work here (your own in-session " +
			"subagents are fine), a dispatched task does not dispatch; nothing was started")
	}
	if active >= limit {
		return errors.New(dispatchlimit.Message(active, limit, surface))
	}
	return nil
}

// dispatchLimit resolves the configured per-conversation cap and the fleet-headroom basis. The
// fleet total counts only reachable, non-dedicated computers that pass the existing hard lines.
func (s *Service) dispatchLimit(ctx context.Context) (int, string) {
	configured := s.hello(ctx).Agents.Dispatch.Limit()
	cfg := s.admissionSettings(ctx)
	if admissionline.DynamicSlotsMode(cfg) != admissionline.DynamicSlotsOn {
		return dispatchlimit.AdvertisedHeadroom(configured, 0)
	}
	free := 0
	for _, c := range s.rankedAdmissionCandidates(ctx, "", func(d Device) bool {
		return len(admissionline.DedicatedCapabilitiesFor(cfg, d.ID, s.canonical)) == 0
	}) {
		free += c.score.FreeSlots()
	}
	return dispatchlimit.AdvertisedHeadroom(configured, free)
}

func (s *Service) finishDispatchA2A(ctx context.Context, start *dispatchA2AStart, session proto.Session, attempted bool, launchErr error) {
	s.a2aHop.FinishDispatch(ctx, start, session, attempted, launchErr)
}

func dispatchA2AStatus(t *a2ahop.Task) string {
	return dispatchlimit.A2AStatus(t.State, t.Disconnected, relaypriority.A2ATerminal(t.State))
}

func dispatchA2AResult(task *a2ahop.Task, head string) string {
	latest := ""
	for i := len(task.Events) - 1; i >= 0; i-- {
		if e := task.Events[i]; e.Kind == "status" && e.State == task.State && e.Text != "" {
			latest = e.Text
			break
		}
	}
	return dispatchlimit.A2AResult(task.ID, task.State, task.Events[0].Delivery, latest, head)
}

func (s *Service) readDispatchA2A(ctx context.Context, from a2ahop.Ref, task *a2ahop.Task, wait time.Duration) (string, error) {
	st, err := s.a2aHop.A2AStore()
	if err != nil {
		return "", err
	}
	c := a2aSessionCaller(from)
	cfg := s.a2aHop.A2AConfig(ctx)
	deadline := time.Now().Add(wait)
	for dispatchA2AStatus(task) == "working" && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(min(dispatchPoll, time.Until(deadline))):
		}
		task, err = s.a2aHop.A2AGet(ctx, st, cfg, c, task.ID)
		if err != nil {
			return "", err
		}
	}
	name := task.TargetMachine
	if m, ok := s.machineByName(ctx, name); ok {
		name = m.Name
	}
	return dispatchA2AResult(task, fmt.Sprintf("Task %s on %s (%s): %s.", task.TargetSession,
		name, cmp.Or(task.Launch.Worktree, task.Launch.CWD), dispatchA2AStatus(task))), nil
}
