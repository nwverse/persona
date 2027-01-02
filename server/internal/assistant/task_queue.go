package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Admission refusals leave the task open with the gate reason on its card.
// Only the hub retries. A full launcher group waits without a deadline.
const (
	admissionQueueSweep       = time.Minute
	admissionQueueInterval    = 90 * time.Second
	admissionQueueMaxAttempts = 10
	admissionQueueMaxWait     = 30 * time.Minute
	// admissionQueueLookback bounds the recent-update side of the database scan; a serialized queue survives downtime.
	admissionQueueLookback = time.Hour
	// blockerWaitQueueKey marks an approved task waiting for prerequisites.
	blockerWaitQueueKey = "todo_blockers"
	// budgetPauseQueueKey marks a task silently paused by workflow budget enforcement until resumed.
	budgetPauseQueueKey = "workflow_budget_paused"
)

func (s *Service) blockerWaitQueue(ctx context.Context, refs []string) *TaskQueue {
	now := time.Now().UTC()
	reason := i18n.T(s.lang(ctx), "assistant-tasks.checking_prerequisites")
	if len(refs) > 0 {
		reason = i18n.T(s.lang(ctx), "assistant-tasks.waiting_for_prerequisites", i18n.Args{"blockers": strings.Join(refs, ", ")})
	}
	return &TaskQueue{Key: blockerWaitQueueKey, Reason: reason, QueuedAt: now, NextAt: now, Blockers: append([]string(nil), refs...)}
}

// TaskQueue persists an admission wait across hub restarts.
type TaskQueue struct {
	Reason           string             `json:"reason"`          // Localized refusal shown on the task card.
	Key              string             `json:"key,omitempty"`   // Stable refusal key, when known.
	Attempt          int                `json:"attempt"`         // Refusals in this queue episode.
	QueuedAt         time.Time          `json:"queued_at"`       // First refusal in this episode.
	NextAt           time.Time          `json:"next_at"`         // Retry deadline or ordinary claim acquisition time.
	Retry            bool               `json:"retry,omitempty"` // A retry has already reported its first failure.
	Claimed          bool               `json:"claimed,omitempty"`
	Blockers         []string           `json:"blockers,omitempty"`
	Gateway          *taskGatewayWait   `json:"gateway_wait,omitempty"`
	Workspace        *taskWorkspaceWait `json:"workspace_wait,omitempty"`
	Placement        *taskPlacementWait `json:"placement_wait,omitempty"`
	ReconnectMachine string             `json:"reconnect_machine,omitempty"`
}

// queueAdmissionRefusal parks a task the admission gate refused instead of failing it. The claim held by the start
// is released in runPlanTaskStart's defer, so a queued task holds no machine or direction slot while it waits.
func (s *Service) queueAdmissionRefusal(planID string, i int, t PlanTask, err error, retry bool) {
	ctx, cancel := context.WithTimeout(context.Background(), taskFailTimeout)
	defer cancel()
	var denied *admissionDeniedError
	if !errors.As(err, &denied) {
		return // only gate refusals queue; other failures keep the ordinary failed-start path
	}
	now := time.Now().UTC()
	reason := denied.msg.Text(s.lang(ctx))
	key := ""
	if denied.reason != nil {
		key = denied.reason.Key
	}
	var q TaskQueue
	before := t.Queue
	if t.claimedGatewayStart() {
		// A peer can finish the task and clear this claim during the start's
		// preflight. Only the exact claim may become an ordinary resource wait.
		q = admissionQueueEntry(now, reason, key, retry, before)
		if !s.replaceTaskQueue(ctx, t, &q, gates.QueueQuotaStart()) {
			return
		}
	} else if err := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		if !sameAdmissionClaim(*pt, t) {
			return
		}
		before = pt.Queue
		q = admissionQueueEntry(now, reason, key, retry, before)
		pt.run = t.run
		pt.Queue = &q
		pt.Placement = queuedPlacement(t, &q)
		pt.Error = ""
		pt.ErrorCode, pt.ErrorArgs = "", nil
	}); err != nil {
		s.logf("task %s: admission queue: persist: %v", t.TodoID, err)
		return
	}
	if q.Attempt == 0 {
		return // the plan was no longer started
	}
	s.logf("task %s: admission queued (attempt %d): %s", t.TodoID, q.Attempt, reason)
	// The current refusal and the last saved refusal must both be resource lines. The notice's durable
	// fingerprint covers the entire queue stretch, so changed readings or a restart cannot repeat it.
	if before != nil && admissionline.ResourceRefusal(before.Key) && admissionline.ResourceRefusal(q.Key) && denied.recommended != "" && !t.canReroute() {
		s.noticeAdmissionWait(ctx, planID, t, q, now, "assistant-tasks.admission_queue_supervision")
	}
}

func admissionQueueEntry(now time.Time, reason, key string, retry bool, before *TaskQueue) TaskQueue {
	cont := before != nil && before.Key != requestGateKey && before.Key != workspaceQueueKey && before.Key != pendingPlacementQueueKey && before.Key != blockerWaitQueueKey && before.Key != budgetPauseQueueKey
	// Leaving a capacity line starts the new line's bounds at the change moment, like a full launcher group.
	reset := cont && (before.Key == gatewayQuotaWaitKey || runtimeBusyWaitKey(before.Key) != runtimeBusyWaitKey(key) || admissionline.CapacityRefusal(before.Key) && !admissionline.CapacityRefusal(key))
	var prev TaskQueue
	if cont {
		prev = *before
	}
	att, at, next, retried, _ := startfailure.NextAdmissionQueue(now, admissionQueueInterval, retry, cont, reset, prev.Attempt, prev.QueuedAt, prev.Retry)
	return TaskQueue{Reason: reason, Key: key, Attempt: att, QueuedAt: at, NextAt: next, Retry: retried, Gateway: prev.Gateway}
}

func admissionWaitKey(planID string, q *TaskQueue) string {
	return startfailure.AdmissionWaitKey(planID, q.QueuedAt)
}

func (s *Service) noticeAdmissionWait(ctx context.Context, planID string, t PlanTask, q TaskQueue, at time.Time, detailKey string) {
	todo, ok := s.book().Now(t.TodoID)
	if !ok || todo.Supervision == nil || todo.DoneAt != nil || todo.Cancelled() {
		return
	}
	s.signal(supervisequeue.Signal{Todo: t.TodoID, Kind: supervisequeue.SigAdmissionWait, Machine: t.Machine,
		Key: admissionWaitKey(planID, &q), At: at,
		Detail: i18n.T(s.lang(ctx), detailKey, i18n.Args{"reason": q.Reason}),
	})
}

// noticeLongPrerequisiteQueue alerts once for an after/request-prerequisite episode queued for over fifteen minutes.
func (s *Service) noticeLongPrerequisiteQueue(ctx context.Context, p *TaskPlan, t PlanTask, now time.Time) {
	if t.Queue == nil || len(t.Queue.Blockers) == 0 || !dispatchguard.QueueReminderDue(t.Queue.QueuedAt, now) {
		return
	}
	todo, ok := s.book().Now(t.TodoID)
	if !ok || todo.DoneAt != nil || todo.Cancelled() || todo.Supervision == nil {
		return
	}
	reason, labels := s.queuedPlanDetails(t)
	detail := dispatchguard.QueuedReceipt(t.Title, reason, labels)
	key := "prerequisite-wait:" + p.ID + "@" + t.Queue.QueuedAt.UTC().Format(time.RFC3339Nano)
	s.signal(supervisequeue.Signal{Todo: t.TodoID, Kind: supervisequeue.SigAdmissionWait, Key: key, At: now, Detail: detail})
}

func (s *Service) queuedPlanDetails(t PlanTask) (reason string, labels []string) {
	if t.Queue == nil {
		return "", nil
	}
	labels = make([]string, 0, len(t.Queue.Blockers))
	for _, id := range t.Queue.Blockers {
		title := ""
		if dep, ok := s.book().Now(id); ok {
			title = dep.Title
		}
		labels = append(labels, dispatchguard.BlockerLabel(id, title))
	}
	return t.Queue.Reason, labels
}

// prerequisiteQueueSignalHolds verifies that the exact queue episode and blockers remain before delivery.
func (s *Service) prerequisiteQueueSignalHolds(ctx context.Context, t todobook.Todo, g supervisequeue.Signal) bool {
	p, i, err := s.currentPlanAssignment(ctx, t)
	if err != nil || p.State != planStarted || i < 0 || i >= len(p.Tasks) {
		return false
	}
	q := p.Tasks[i].Queue
	return q != nil && len(q.Blockers) > 0 && g.Key == "prerequisite-wait:"+p.ID+"@"+q.QueuedAt.UTC().Format(time.RFC3339Nano)
}

func (s *Service) admissionWaitSignalHolds(ctx context.Context, t todobook.Todo, g supervisequeue.Signal) (holds bool, err error) {
	p, i, err := s.currentPlanAssignment(ctx, t)
	if errors.Is(err, errTaskNotInPlan) || errors.Is(err, errPlanNotFound) {
		// Automatic placement queues before Agent binding; match its pending queue by fingerprint.
		if pp, _, pt, ok := s.findPendingPlacementTask(ctx, t.ID); ok && pt.Queue != nil &&
			admissionWaitKey(pp.ID, pt.Queue) == g.Key && (t.ReopenedAt == nil || !t.ReopenedAt.After(pt.Queue.QueuedAt)) {
			return true, nil
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	task := p.Tasks[i]
	// The fingerprint covers the queue episode; a cleared queue or reopened todo drops the signal.
	return p.State == planStarted && task.Queue != nil &&
		(t.ReopenedAt == nil || !t.ReopenedAt.After(task.Queue.QueuedAt)) &&
		admissionWaitKey(p.ID, task.Queue) == g.Key, nil
}

// admissionQueueLoop retries queued starts until they pass the gate or exceed the queue bounds.
func (s *Service) admissionQueueLoop(ctx context.Context) {
	placementrank.RunDurationWakeLoop(ctx, s.admission.wake.Chan(), admissionQueueSweep, func(c context.Context) time.Duration {
		s.tasks.admissionClaimsRecovered.Retry(c, taskFailTimeout, s.tasks.recoverBefore, s.recoverAdmissionQueueClaims, s.logf)
		return placementrank.NextWakeDelay(s.taskMetaNow(), s.sweepAdmissionQueueDue(c), admissionQueueSweep)
	})
}

// Specialized waits and no-replay launches retain their own recovery policy.
func admissionQueueClaimRecoverable(pt PlanTask, q *TaskQueue) bool {
	return q != nil && startfailure.AdmissionQueueClaimRecoverable(q.Claimed,
		q.Key == workspaceQueueKey || q.Workspace != nil || q.Key == pendingPlacementQueueKey || q.Placement != nil ||
			q.Gateway != nil || q.Key == requestGateKey, pt.startWithoutReplay())
}

// Retry failed writes against the original claims on the next sweep.
func (s *Service) recoverAdmissionQueueClaims(ctx context.Context, before time.Time) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	plans, err := s.readQueueCandidatePlans(ctx)
	if err != nil {
		return err
	}
	return s.recoverAdmissionQueueClaimsIn(ctx, plans, before)
}

func (s *Service) recoverAdmissionQueueClaimsIn(ctx context.Context, plans []*TaskPlan, before time.Time) error {
	return s.tasks.admissionClaimsRecovered.Recover(s.tasks.starts.AdmissionBusy, func(visit taskapp.VisitAdmission) {
		for _, p := range plans {
			if p.State != planStarted {
				continue
			}
			for i, pt := range p.Tasks {
				q := cmp.Or(pt.Queue, pt.closedAdmission)
				// TrackAdmission precedes the claim write. Wall time cannot identify its owner.
				if pt.TodoID == "" || pt.Error != "" || !admissionQueueClaimRecoverable(pt, q) || pt.reconnectQueued() && q.QueuedAt.After(before) {
					continue
				}
				pt.planID, pt.planIndex, pt.Queue = p.ID, i, q
				snapshot := startfailure.ClaimSnapshot(q, pt.run, pt.StartOpID)
				visit(p.ID, i, pt.TodoID, snapshot, func() error {
					if err := s.book().Ensure(ctx, pt.TodoID); err != nil {
						return err
					}
					todo, ok := s.book().Resident(pt.TodoID)
					closed := todo.DoneAt != nil || todo.Cancelled()
					if pt.closedAdmission != nil || ok && closed && pt.sentAdmission() {
						return s.reconcileAdmissionStart(ctx, p, pt, true)
					}
					if !ok || closed || db.TodoPutOff(todo.SomedayUntil) || pt.hasOtherAgent(todo) && !pt.sentAdmission() || s.planRequestGate(pt) != "" {
						return taskapp.AdmissionWrite(s.replaceTaskQueue(ctx, pt, nil, gates.QueueCAS()))
					}
					if pt.startAttempt == nil && (pt.reconnectQueued() || pt.StartOpID != "" || q.ReconnectMachine != "") {
						return s.reconcileAdmissionStart(ctx, p, pt, false)
					}
					released := *q
					released.Claimed = false
					released.NextAt = startfailure.ReleasedDeadline(q.NextAt, time.Now().UTC(), admissionQueueInterval, pt.reconnectQueued(), q.Key == blockerWaitQueueKey)
					return taskapp.AdmissionWrite(s.replaceTaskQueue(ctx, pt, &released, gates.QueueCAS()))
				})
			}
		}
	})
}

func (s *Service) sweepAdmissionQueue(ctx context.Context) {
	_ = s.sweepAdmissionQueueDue(ctx)
}

// sweepAdmissionQueueDue runs one pass with per-entry bounded contexts and returns the earliest
// future NextAt among open admission entries so admissionQueueLoop avoids rigid 60s lag.
func (s *Service) sweepAdmissionQueueDue(ctx context.Context) time.Time {
	listCtx, listCancel := placementrank.ProbeContext(ctx)
	if err := s.ensureTodosLoaded(listCtx); err != nil {
		listCancel()
		s.logf("admission queue: load todos: %v", err)
		return time.Time{}
	}
	now := time.Now().UTC()
	boostOn := prioritizeOwnerRequestsOf(s.settings(listCtx))
	type queuedEntry struct {
		plan *TaskPlan
		idx  int
		pt   PlanTask
		todo todobook.Todo
	}
	var entries []queuedEntry
	for _, p := range s.queueCandidatePlans(listCtx) {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			pt.Queue = cmp.Or(pt.Queue, pt.closedAdmission)
			if pt.Queue != nil {
				td, _ := s.book().Now(pt.TodoID)
				entries = append(entries, queuedEntry{plan: p, idx: i, pt: pt, todo: td})
			}
		}
	}
	listCancel()
	if boostOn && len(entries) > 1 {
		slices.SortStableFunc(entries, func(a, b queuedEntry) int {
			return autonomy.CompareAdmissionQueueEntry(true,
				a.todo.OwnerRequested, a.todo.OwnerPriorityOverride, a.todo.Priority, a.pt.Queue.QueuedAt, a.plan.CreatedAt, a.plan.ID, a.idx, a.pt.TodoID,
				b.todo.OwnerRequested, b.todo.OwnerPriorityOverride, b.todo.Priority, b.pt.Queue.QueuedAt, b.plan.CreatedAt, b.plan.ID, b.idx, b.pt.TodoID)
		})
	}
	var nextWake time.Time
	for _, e := range entries {
		func(e queuedEntry) {
			p, i, pt, q := e.plan, e.idx, e.pt, e.pt.Queue
			cctx, cancel := placementrank.ProbeContext(ctx)
			defer cancel()
			if pt.closedAdmission != nil {
				if !s.tasks.starts.AdmissionBusy(pt.TodoID) && !s.tasks.admissionClaimsRecovered.Tracks(p.ID, i, pt.TodoID, startfailure.ClaimSnapshot(q, pt.run, pt.StartOpID)) {
					pt.planID, pt.planIndex = p.ID, i
					if err := s.reconcileAdmissionStart(cctx, p, pt, true); err != nil && !errors.Is(err, startfailure.ErrStillPending) {
						s.logf("task %s: reconcile closed start: %v", pt.TodoID, err)
					}
				}
				return
			}
			clearEnded := func() {
				if err := s.patchPlanTask(cctx, p.ID, i, func(t *PlanTask) {
					if t.TodoID == pt.TodoID && !t.sentAdmission() && startfailure.SameQueue(t.Queue, q) {
						t.Queue = nil
					}
				}); err != nil {
					s.logf("task %s: admission queue: clear ended task: %v", pt.TodoID, err)
				}
			}
			if readErr := s.book().Ensure(cctx, pt.TodoID); readErr != nil {
				s.logf("task %s: admission queue: read todo: %v", pt.TodoID, readErr)
				return
			}
			todo, ok := s.book().Resident(pt.TodoID)
			loaded := true
			if loaded && (!ok || todo.DoneAt != nil || todo.Cancelled()) {
				if q.Key == pendingPlacementQueueKey {
					s.placementSched.cooldowns.ClearTask(pt.TodoID)
				}
				clearEnded()
				return
			}
			s.noticeLongPrerequisiteQueue(cctx, p, pt, now)
			if pt.reconnectQueued() {
				s.sweepReconnectStart(cctx, p, i, pt, now)
				return
			}
			if q.Key == workspaceQueueKey || q.Key == pendingPlacementQueueKey {
				return
			}
			if q.Key == budgetPauseQueueKey {
				if !q.Claimed {
					wakeBudgetPausedTask(s, cctx, p, i, pt, false)
				}
				return
			}
			if q.Gateway != nil {
				s.retryGatewayWait(cctx, p, i, pt, now)
				return
			}
			if q.Claimed {
				return
			}
			if q.NextAt.After(now) && !s.admissionLineClear(cctx, now, pt, q) ||
				stopLossCtrl(s).Evaluate(stopLossTarget(s, cctx, pt.TodoID, "", pt.Machine, pt.Launcher, pt.Model, "")).DrainsNewOnly() {
				if at := q.NextAt; at.After(now) && (nextWake.IsZero() || at.Before(nextWake)) {
					nextWake = at
				}
				return
			}
			if db.TodoPutOff(todo.SomedayUntil) || pt.RequestGate != "" && todo.ReopenedAt != nil && todo.ReopenedAt.After(q.QueuedAt) {
				clearEnded()
				return
			}
			// Notify once per uncapped capacity stretch; the fingerprint and durable dedupe cover sweeps and restarts.
			if admissionline.CapacityRefusal(q.Key) && now.Sub(q.QueuedAt) >= admissionQueueMaxWait {
				detailKey := "assistant-tasks.admission_queue_waiting_supervision"
				if !pt.canReroute() {
					detailKey = "assistant-tasks.admission_queue_supervision"
				}
				s.noticeAdmissionWait(cctx, p.ID, pt, *q, now, detailKey)
			}
			if s.runtimeBusyExpired(cctx, q, now) {
				s.failQueuedStart(cctx, p, i, pt, q)
				return
			}
			readiness, err := s.taskTodoReadiness(cctx, todo, pt)
			if err != nil {
				s.logf("task %s: admission queue: read prerequisites: %v", pt.TodoID, err)
				return
			}
			if pt.RequestGate != "" {
				s.startPlanTaskAsync(p.ID, p.Conversation, i, pt, q.Retry, nil)
				return
			}
			if !readiness.ready() {
				return
			}
			if queueExpired(q, now) {
				s.failQueuedStart(cctx, p, i, pt, q)
				return
			}
			s.retryQueuedStart(cctx, p, i, pt)
		}(e)
	}
	wctx, wcancel := placementrank.ProbeContext(ctx)
	s.sweepWorkspaceQueues(wctx)
	budgetRuntime(s).FlushDigest(wctx, now)
	sweepExpiredStopLoss(s, wctx)
	wcancel()
	return nextWake
}

// Check only the original gate line on the current machine, without RPCs or
// reservations. Unknown lines wait until NextAt. Dispatch rechecks atomically.
func (s *Service) admissionLineClear(ctx context.Context, now time.Time, pt PlanTask, q *TaskQueue) bool {
	// Resolve limits the same way placeStart does for this start (settings, tier/default launcher, pool),
	// so the line checked here matches the line the retry's gate enforces.
	cfg := s.admissionSettings(ctx)
	direction := s.taskDirection(ctx, &pt)
	gateOff := s.devs == nil || cfg.Enabled != nil && !*cfg.Enabled
	switch q.Key {
	case admissionGroupFullKey, admissionRuntimePoolFullKey:
		if gateOff {
			return true
		}
		// A dynamic preset does not identify a launcher group until dispatch.
		if q.Key == admissionGroupFullKey && pt.Launcher == "" && pt.Tier == "" && pt.Model == "" && pt.Pool == "" {
			if defaults, _, ok := s.taskStartDefaults(ctx, &pt); ok && len(defaults.Presets) > 0 {
				return false
			}
		}
		launcher, err := s.fallbackTaskLauncher(ctx, pt, pt.Machine)
		if err != nil {
			return false
		}
		launcher = s.models().StartLauncher(ctx, launcher)
		lim := s.limitsForAt(ctx, now, pt.Machine, direction, pt.Project, cfg).WithLauncher(cfg, launcher)
		if q.Key == admissionGroupFullKey {
			return s.groupViolation(s.withPoolLimit(ctx, lim, pt.Pool, launcher)) == nil
		}
		lim = lim.WithWorkload(placementrank.TaskWorkload(pt.PlacementConstraints))
		return s.machineViolation(ctx, pt.Machine, lim) == nil
	case "assistant-tasks.admission_direction_full":
		if gateOff || direction == "" {
			return true
		}
		lim := s.limitsForAt(ctx, now, pt.Machine, direction, pt.Project, cfg)
		return admissionline.DirectionLineClear(s.directionInFlight(ctx, direction), lim.DirectionCap())
	default:
		if !placementrank.IsMachineResourceGateKey(q.Key) {
			return false
		}
		if gateOff {
			return true
		}
		lim := s.limitsForAt(ctx, now, pt.Machine, direction, pt.Project, cfg)
		lim = lim.WithWorkload(placementrank.TaskWorkload(pt.PlacementConstraints))
		if pt.PlacementConstraints != nil {
			lim = lim.WithResourceLock(pt.PlacementConstraints.ResourceLock)
		}
		return s.machineViolation(ctx, pt.Machine, lim) == nil && s.resourceLockViolation(ctx, pt.Machine, lim.ResourceLock()) == nil
	}
}

// queueBounded says the generic bounds apply. Capacity waits (resources, direction, group, resource lock) are
// uncapped; prerequisite, quota, workspace, placement, blocker and busy-runtime waits manage their own.
func queueBounded(q *TaskQueue) bool {
	return !admissionline.CapacityRefusal(q.Key) && q.Key != requestGateKey && q.Key != gatewayQuotaWaitKey && q.Key != workspaceQueueKey &&
		q.Key != pendingPlacementQueueKey && q.Key != blockerWaitQueueKey && q.Key != budgetPauseQueueKey && !runtimeBusyWaitKey(q.Key)
}

func queueExpired(q *TaskQueue, now time.Time) bool {
	return startfailure.AdmissionQueueExpired(queueBounded(q), q.Attempt, admissionQueueMaxAttempts, q.QueuedAt, now, admissionQueueMaxWait)
}

// Keep the claim through the async gate check. Refusals park a new entry,
// completion clears it, and an early exit releases only this acquisition.
func (s *Service) retryQueuedStart(ctx context.Context, p *TaskPlan, i int, pt PlanTask) {
	pt.planID, pt.planIndex = p.ID, i
	prev := *pt.Queue
	next := prev
	next.Claimed = true
	// While claimed there is no scheduled retry. Stamp each acquisition so a
	// late completion cannot compare equal after a release and a new claim.
	next.NextAt = time.Now().UTC()
	pt.startClaim = s.tasks.starts.TrackAdmission(pt.TodoID)
	if !s.replaceTaskQueue(ctx, pt, &next, gates.QueueDispatch()) {
		s.tasks.starts.Finish(pt.startClaim, proto.Session{}, false)
		return
	}
	attempted := &atomic.Bool{}
	pt.Queue = &next
	pt.launchAttempted = attempted
	s.logf("task %s: admission queue: retrying start on %s", pt.TodoID, pt.Machine)
	// The same kind of start the gate refused: a first start that now fails past the gate is told as one (#8092).
	s.startPlanTaskAsync(p.ID, p.Conversation, i, pt, next.Retry, func() {
		releaseOrphanedQueueClaim(s, pt, prev, attempted.Load())
	})
}

// Compare the exact preflight claim. A launch marker or a later claim
// makes this cleanup a no-op, even when the earlier callback arrives late.
func releaseOrphanedQueueClaim(s *Service, pt PlanTask, prev TaskQueue, launchAttempted bool) {
	if pt.startWithoutReplay() && launchAttempted {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), taskFailTimeout)
	defer cancel()
	if todo, ok := s.book().Now(pt.TodoID); !ok || todo.DoneAt != nil || todo.Cancelled() || db.TodoPutOff(todo.SomedayUntil) ||
		pt.hasOtherAgent(todo) ||
		s.planRequestGate(pt) != "" {
		s.replaceTaskQueue(ctx, pt, nil, gates.QueueCAS())
		return
	}
	released := prev
	released.Claimed = false
	released.NextAt = time.Now().UTC().Add(admissionQueueInterval)
	s.replaceTaskQueue(ctx, pt, &released, gates.QueueCAS())
}

// clearAdmissionQueue drops a task's queue marker once a retry got past the gate: its agent started for good, or its
// start failed for another reason.
func (s *Service) clearAdmissionQueue(ctx context.Context, planID string, i int, todoID string) {
	if err := s.patchPlanTask(ctx, planID, i, func(t *PlanTask) {
		if t.TodoID == todoID && t.Queue != nil {
			t.Queue = nil
		}
	}); err != nil {
		s.logf("task %s: admission queue: clear past the gate: %v", todoID, err)
	}
}

// Report an interrupted or expired start once, including failed retries (#6027).
func (s *Service) failQueuedStart(ctx context.Context, p *TaskPlan, i int, pt PlanTask, q *TaskQueue) bool {
	limit := admissionQueueMaxWait
	if runtimeBusyWaitKey(q.Key) {
		limit = s.runtimeBusyMaxWait(ctx)
	}
	interrupted := q.Key == reconnectStartQueue && q.Claimed && time.Now().Before(q.NextAt) || pt.ordinaryAdmissionClaim() && pt.startAttempt == nil && (pt.StartOpID != "" || q.ReconnectMachine != "")
	reason := startfailure.QueueFailure(s.lang(ctx), limit, q.Reason, interrupted, q.Key == reconnectStartQueue)
	remedied := pt.Start != nil && pt.Start.State == remedying
	observed := pt.run
	var err error
	if observed == nil {
		err = s.queuePlanTodo(ctx, &pt)
	}
	if todo, _ := s.book().Now(pt.TodoID); err == nil && pt.hasOtherAgent(todo) && !pt.sentAdmission() {
		err = db.ErrTodoStateConflict // linked meanwhile: not a failed start
	} else if err == nil && pt.ordinaryAdmissionClaim() {
		var superseded bool
		superseded, err = s.failStartAttempt(ctx, p.ID, i, pt, reason)
		if superseded {
			return true
		}
	} else if err == nil {
		err = s.failTodo(ctx, pt.TodoID, reason, pt.run) // whatever the to-do waits on by now
	}
	if err != nil {
		if errors.Is(err, db.ErrTodoRunChanged) {
			pt.planID, pt.planIndex = p.ID, i
			pt.run = observed
			s.replaceTaskQueue(ctx, pt, nil, gates.QueueCAS())
		}
		s.logf("task %s: admission queue: fail: %v", pt.TodoID, err)
		return false
	}
	s.rejectPlannedHandoff(ctx, &pt, errors.New(reason))
	var failedPlacement *placement
	applied := false
	if err := s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) {
		if !sameStartSettlement(*t, pt) {
			return
		}
		applied = true
		t.Queue = nil
		t.Error = reason
		if t.Placement != nil {
			cp := *t.Placement
			cp.Candidates = t.Placement.cloneCandidates()
			cp.markFailed(firstNonEmpty(t.Machine, cp.Target), reason)
			t.Placement = &cp
			failedPlacement = t.Placement
		}
		if remedied && t.Start != nil {
			t.Start.State, t.Start.Pane, t.Start.At = remedyFailed, "", time.Now().UTC()
		}
	}); err != nil {
		s.logf("plan %s: task %d's queue timeout: %v", p.ID, i, err)
		return false
	}
	if !applied {
		return true
	}
	if failedPlacement != nil {
		s.savePlacement(ctx, failedPlacement)
	}
	if remedied {
		s.remedyStep(ctx, p.Conversation, pt.TodoID, startRemedyBody{Action: "gave_up", By: "hub", Attempt: pt.Start.Attempt, Reason: reason})
	}
	if err := s.reportInterruptedStart(ctx, p, pt, reason); err != nil {
		s.logf("task %s: admission queue: receipt: %v", pt.TodoID, err)
	}
	s.logf("task %s: admission queue: gave up after %d attempt(s) (queue=%s): %s", pt.TodoID, q.Attempt, cmp.Or(q.Key, "admission"), q.Reason)
	return true
}

// queueCandidatePlans returns recently updated or durably queued started plans, from the database or the in-memory
// store, without returning unrelated historical plans. Queue writes refresh updated_at; created_at may be older.
func (s *Service) queueCandidatePlans(ctx context.Context) []*TaskPlan {
	plans, err := s.readQueueCandidatePlans(ctx)
	if err != nil {
		s.logf("admission queue: list plans: %v", err)
	}
	return plans
}

func (s *Service) readQueueCandidatePlans(ctx context.Context) ([]*TaskPlan, error) {
	return plansFromRows(s.tasks.planBook.Queued(ctx, s.store(), time.Now().Add(-admissionQueueLookback)))
}

// Only a dispatch queue contributes to the waiting projection. Closed receipts do not.
func (s *Service) queuedTodoTasks(ctx context.Context) (map[string]*PlanTask, error) {
	plans, err := s.readQueueCandidatePlans(ctx)
	if err != nil {
		return nil, err
	}
	return taskapp.QueuedAssignments(plans, func(p *TaskPlan) ([]PlanTask, bool) { return p.Tasks, p.State == planStarted },
		func(t *PlanTask) (string, bool) { return t.TodoID, t.Queue != nil }), nil
}

func (s *Service) queuedTodoTasksForIDs(ctx context.Context, ids []string) (map[string]*PlanTask, error) {
	return taskapp.QueuedAssignmentsForIDs(ctx, s.store(), ids, func(row db.TaskPlanRow) []PlanTask { return planFromRow(row).Tasks })
}

// A claim without a node receipt must change durably before the first send.
// Otherwise recovery can release the preflight claim while the node is starting.
func (t PlanTask) ordinaryAdmissionClaim() bool {
	return !t.reconnectQueued() && admissionQueueClaimRecoverable(t, t.Queue)
}

func sameAdmissionClaim(current, attempt PlanTask) bool {
	return !attempt.ordinaryAdmissionClaim() || current.TodoID == attempt.TodoID && (attempt.Queue.ReconnectMachine == "" || current.StartOpID == attempt.StartOpID) && startfailure.SameQueue(current.Queue, attempt.Queue)
}

func (t PlanTask) sentAdmission() bool {
	return t.ordinaryAdmissionClaim() && t.startAttempt == nil && t.StartOpID != ""
}

func (t PlanTask) unansweredAdmission(err error) bool {
	return err != nil && startfailure.LaunchDispatched(t.sentAdmission(), err) &&
		(taskStartUnconfirmed(err) || models.StartWaitEnded(err) && nodeDelivered(err) != "none")
}

// A late link also requires a closed to-do or an interruption under lock.
func (t PlanTask) matchesClearedLaunch(current PlanTask) bool {
	return t.sentAdmission() && current.Queue == nil &&
		current.StartOpID == t.StartOpID && current.run != nil && t.run != nil &&
		*current.run == *t.run && current.TodoID == t.TodoID && current.startAttempt == nil
}

func (t PlanTask) guardAdmission(ctx context.Context, linking, requireClosed bool) context.Context {
	if !t.ordinaryAdmissionClaim() {
		return ctx
	}
	machine, since := taskapp.ClaimTarget(t.sentAdmission(), cmp.Or(t.Queue.ReconnectMachine, t.Machine), t.Queue.NextAt, t.Queue.QueuedAt, time.Now())
	return db.WithPlanClaimCheck(ctx, machine, since, func(raw json.RawMessage, closed bool) bool {
		var stored storedPlanTask
		if json.Unmarshal(raw, &stored) != nil || requireClosed && !closed {
			return false
		}
		current := stored.PlanTask
		current.run, current.startAttempt = stored.Run, stored.StartAttempt
		if stored.ClosedAdmission != nil || t.closedAdmission != nil {
			return linking && closed && t.matchesClearedLaunch(current) && startfailure.SameQueue(stored.ClosedAdmission, t.Queue)
		}
		return current.StartOpID == t.StartOpID && (sameAdmissionClaim(current, t) || linking && (closed || current.Error != "") && t.matchesClearedLaunch(current))
	})
}

func (s *Service) recordAdmissionLaunch(ctx context.Context, t *PlanTask, machine string) error {
	next := *t.Queue
	next.ReconnectMachine = machine
	alreadyRecorded := false
	changed, err := s.editPlanTask(ctx, t.planID, t.planIndex, nil, func(pt *PlanTask) error {
		if !sameStartSettlement(*pt, *t) {
			return startfailure.ErrAttemptSuperseded
		}
		// A refused option can retry the same target without changing the stored JSON.
		alreadyRecorded = pt.Queue.ReconnectMachine == machine && pt.StartOpID == t.StartOpID
		pt.Queue, pt.run = &next, t.run
		pt.StartOpID, pt.dispatchActionKey = t.StartOpID, t.dispatchActionKey
		return nil
	})
	if err == nil && (changed || alreadyRecorded) {
		t.Queue = &next
	} else if err == nil {
		return startfailure.ErrAttemptSuperseded
	}
	return err
}

// An operation ID lets us ask about a launch even on a node that cannot
// deduplicate it. An absent or inconclusive answer never authorizes a replay.
func (s *Service) reconcileAdmissionStart(ctx context.Context, p *TaskPlan, pt PlanTask, closed bool) error {
	if closed && !pt.sentAdmission() {
		return startfailure.ErrAttemptSuperseded
	}
	machine := cmp.Or(pt.Queue.ReconnectMachine, pt.Machine)
	stale, err := taskapp.StaleClosedAdmission(ctx, s.todoDB(), pt.TodoID, pt.closedAdmission != nil)
	if err != nil {
		return err
	}
	if !stale {
		status, ok := s.queryStartOpStatus(ctx, machine, pt.StartOpID)
		if ok {
			if pt.sentAdmission() && status.State == proto.StartStatusPending && (closed || time.Now().Before(pt.Queue.NextAt.Add(pt.planStartTimeout()))) {
				return startfailure.ErrStillPending
			}
			row, stopped, _ := startfailure.UnkeyedStartOutcome(status, pt.TodoID, machine, "",
				func() (map[string]bool, bool) { return s.knownTodoSessionIDs(ctx, machine) },
				func(sid string) proto.Session { row, _ := s.session(ctx, machine, sid); return row },
				func(sid string) bool { _, stopped := s.startedSession(ctx, machine, sid); return stopped })
			pt.startedAgent = row.Agent
			// A closed task registers even a permission mismatch for retirement only.
			if closed && row.SessionID != "" {
				return s.linkPlanAgent(ctx, pt, machine, row.SessionID, true)
			}
			if row.SessionID != "" && !(pt.Readonly && startfailure.SessionReportsWritable(row)) {
				if s.startAttemptSuperseded(ctx, p.ID, pt.planIndex, pt) || s.linkPlanAgent(ctx, pt, machine, row.SessionID, false) != nil {
					return taskapp.AdmissionWrite(false)
				}
				return s.patchPlanTask(ctx, p.ID, pt.planIndex, func(current *PlanTask) {
					if sameStartSettlement(*current, pt) {
						current.Queue, current.StartOpID, current.dispatchActionKey = nil, "", ""
					}
				})
			}
			stale = closed && stopped
		}
	}
	if stale {
		return s.patchPlanTask(ctx, p.ID, pt.planIndex, func(current *PlanTask) {
			if pt.matchesClearedLaunch(*current) && startfailure.SameQueue(current.closedAdmission, pt.Queue) {
				current.closedAdmission, current.StartOpID = nil, ""
			}
		})
	}
	if closed {
		return startfailure.ErrStillPending
	}
	if s.startAttemptSuperseded(ctx, p.ID, pt.planIndex, pt) {
		return startfailure.ErrAttemptSuperseded
	}
	return taskapp.AdmissionWrite(s.failQueuedStart(ctx, p, pt.planIndex, pt, pt.Queue))
}
