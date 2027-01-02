package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/deployverify"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/parkwaitguard"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	agentWaitFallbackPrefix = "The watched condition ended, but the waiting Agent could not be resumed: "
	defaultAgentWait        = stages.UnobservedWait
)

func waitUntilMessageID(todoID string, p *todobook.TaskReview) string {
	return taskapp.AgentWaitMessageID(todoID, p.At, p.AgentWait.Identity())
}

// waitUntilArgs mirrors the MCP schema. Exactly one condition form is admitted.
type waitUntilArgs struct {
	Background     string                   `json:"background_task,omitempty"`
	Reason         string                   `json:"reason"`
	Until          string                   `json:"until"`
	Target         string                   `json:"target,omitempty"`
	URL            string                   `json:"url,omitempty"`
	PREvent        string                   `json:"pr_event,omitempty"`
	Watch          *todobook.ParkWatch      `json:"watch,omitempty"`
	RecheckURL     *string                  `json:"recheck_url_if_approval_required,omitempty"`
	DeployContains *todobook.ParkDeployment `json:"deploy_contains,omitempty"`
}

func waitUntilArgumentError(a waitUntilArgs, err error) error {
	return callerror.WaitUntilArguments(err, a.Watch != nil, a.URL != "" || a.PREvent != "", a.DeployContains != nil)
}

func (s *Service) waitUntilOn(ctx context.Context) bool {
	v := s.settings(ctx).WaitUntil
	return v != nil && *v
}

// waitUntilCaller resolves the caller through the manager's authenticated session index. Main, leaders, standalone
// conversations and sessions without an open todo are not execution workers for this tool.
func (s *Service) waitUntilCaller(ctx context.Context, machine, session string) (todobook.Todo, bool) {
	if session == "" {
		return todobook.Todo{}, false
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, false
	}
	canon := s.canonical(machine)
	t, ok := s.book().ActiveTodo([2]string{canon, session})
	if !ok || t.DoneAt != nil {
		return todobook.Todo{}, false
	}
	for _, a := range t.Agents {
		if s.canonical(a.MachineID) == canon && a.SessionID == session && a.Active() && a.Source == sourceLeader {
			return todobook.Todo{}, false
		}
	}
	return t, true
}

func (s *Service) waitUntilAvailable(ctx context.Context, machine, session string) bool {
	if !s.waitUntilOn(ctx) {
		return false
	}
	_, ok := s.waitUntilCaller(ctx, machine, session)
	return ok
}

func (s *Service) toolWaitUntil(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	if !s.waitUntilOn(ctx) {
		return "", errors.New("wait_until is disabled; enable “Let Agents wait for external results” in Settings, or keep reporting progress")
	}
	machine = s.canonical(machine)
	t, ok := s.waitUntilCaller(ctx, machine, session)
	if !ok {
		return "", errors.New("wait_until is available only to an execution Agent bound to its own open supervised task")
	}
	if t.Supervision == nil || t.Supervision.Supervisor == "" {
		var supervised bool
		t, supervised = s.ensureSupervisor(ctx, t.ID)
		if !supervised {
			return "", errors.New("wait_until requires a supervised open task; report to your supervisor instead")
		}
	}
	now := time.Now().UTC()
	if p := t.Supervision.Parking(); p != nil {
		switch classifyAgentWaitPark(s, t, p, machine, session, now) {
		case taskapp.AgentWaitAlreadyWaiting:
			return parkwatch.ExistingAnswer(t.ID, p.Until, p.Evidence.IsScheduledRecheck()), nil
		case taskapp.AgentWaitRejectSupervisorOwned:
			return "", errors.New("the task already has a supervisor-owned wait or review; end this turn and let the supervisor decide")
		}
	}
	if taskapp.OwnerActionHeld(t.Supervision.StateOf(t)) {
		return "", errors.New("the task is already waiting for supervisor review or an owner decision; wait for that outcome instead of registering another external wait")
	}
	if r := latestAgentWaitReview(t); r != nil && s.canonical(r.AgentWait.Machine) == machine && r.AgentWait.Session == session &&
		taskapp.AgentWaitActive(r.AgentWait.Outcome, r.AgentWait.WakeSentAt, r.Until, now, r.AgentWait.Fallback, r.WatchStopped) {
		return parkwatch.ExistingAnswer(t.ID, r.Until, r.Evidence.IsScheduledRecheck()), nil
	}
	var a waitUntilArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", waitUntilArgumentError(a, fmt.Errorf("arguments: %w", err))
	}
	a.Reason = strings.TrimSpace(a.Reason)
	if a.Reason == "" {
		return "", waitUntilArgumentError(a, errors.New("reason is required: name the deployment, batch, PR, Agent or other external result"))
	}
	if a.Watch != nil {
		resolved, err := s.resolveWaitMachine(ctx, machine, a.Watch.Machine)
		if err != nil {
			return "", waitUntilArgumentError(a, err)
		}
		a.Watch.Machine = resolved
	}
	if a.Background != "" {
		mixed := a.Watch != nil || a.URL != "" || a.PREvent != "" || a.DeployContains != nil || a.RecheckURL != nil
		if err := dc.AdmitBackground(ctx, s.store(), t.Project, t.ID, t.Supervision.Supervisor, a.Background, mixed); err != nil {
			return "", errors.New("background wait unavailable or job not bound to this task")
		}
	}
	p, err := s.waitUntilPark(ctx, a, now)
	if err != nil {
		return "", waitUntilArgumentError(a, err)
	}
	// A reason that really waits on the supervisor merging/approving/ruling is not an observable
	// external condition; refuse the silent self-park and route the Agent to report. The guidance is
	// already executable, so it is returned without generic condition examples.
	if err := parkwaitguard.AgentWaitAdmission(p.Reason, p.Evidence.Target, p.Evidence.Wake, parkEvidenceHasExternalObject(p.Evidence)); err != nil {
		return "", err
	}
	prWarn, err := s.admitPRWait(ctx, p.Evidence, t.Supervision.Parking()) // the same PR: a takeover or a re-registration
	if err != nil {
		return "", err
	}
	ask := parkWatchAsk{Todo: t, Machine: machine, Session: session, Agent: true}
	if err := s.approveParkWatchOrRecheck(ctx, ask, &p, a.RecheckURL, a.Target, a.Until); err != nil {
		return "", err
	}
	previousKind, previousOn := t.WaitingKind, t.WaitingOn
	var supersedeAt time.Time
	notifySupervisor := false
	if prior := t.Supervision.Parking(); prior != nil {
		supersedeAt = prior.At
		notifySupervisor = prior.AgentWait == nil || prior.AgentWait.NotifySupervisor
		if prior.AgentWait != nil {
			previousKind, previousOn = prior.AgentWait.PreviousKind, prior.AgentWait.PreviousOn
		}
	}
	w := &todobook.AgentWaitState{Background: a.Background, ID: fmt.Sprintf("%s@%d", session, now.UnixNano()), Machine: machine, Session: session,
		PreviousKind: previousKind, PreviousOn: previousOn, NotifySupervisor: notifySupervisor}
	if err := s.admitAgentWait(ctx, t, p, w, now, supersedeAt); err != nil {
		return "", err
	}
	if w.Background != "" {
		s.startAgentWaitSweep(ctx, now)
	}
	if p.Evidence.IsScheduledRecheck() {
		return parkwatch.RecheckAnswer(t.ID, p.Until, assistantwire.WaitRecheckWaiting, "Scheduled recheck registered. End this turn. The hub will resume this session at the recheck time."), nil
	}
	instruction := "Wait registered. End this turn now; do not poll or repeat status commands. The hub will resume this exact session when the condition is met or at the timeout." + prWarn
	return fmt.Sprintf(`{"ok":true,"todo_id":%q,"until":%q,"state":"waiting","instruction":%q}`,
		t.ID, p.Until.Format(time.RFC3339), instruction), nil
}

// resolveWaitMachine accepts the calling computer, a configured id, its display name or the node's stable UID.
// The watch runner routes by canonical configured id; an unknown value must fail at admission rather than park and
// fail later with an offline/unsupported observation.
func (s *Service) resolveWaitMachine(ctx context.Context, caller, requested string) (string, error) {
	return dc.ResolveWaitMachine(caller, requested, s.canonical, func(id string) bool { _, ok := s.fleetMachineByID(id, true); return ok }, s.devs, s.logicalHistory().PhysicalDevices())
}

func (s *Service) waitUntilPark(ctx context.Context, a waitUntilArgs, now time.Time) (todobook.Parked, error) {
	if a.Background != "" {
		p, err := dc.BuildBackgroundPark(dc.NewBackgroundParkArgs(a.Background, a.Reason, a.Until, defaultAgentWait, now, clipOneLine, parseParkUntil))
		return todobook.Parked{Reason: p.Reason(), Until: p.Until(), WaitingOn: todobook.ParkExternalEvent, Evidence: &todobook.ParkEvidence{Kind: "external_event", Target: p.Target(), Wake: p.Evidence(), NextActor: todobook.NextActorExternal}}, err
	}
	watchMachine, deployCommit := "", ""
	var deployAdmission parkDeploymentAdmission
	if a.Watch != nil {
		watchMachine = a.Watch.Machine
	}
	if d := a.DeployContains; d != nil {
		deployCommit = d.Commit
		cfg, ok := s.savedSettings(ctx)
		verifier, _ := s.ext.(deployverify.Verifier)
		deployAdmission = deployverify.AdmitWait(ctx, verifier, *d, ok && cfg.DeployVerify.On())
	}
	target, err := taskapp.ValidateWaitUntilCondition(a.Watch != nil, watchMachine, a.URL, a.PREvent,
		todobook.GithubIssueURL(a.URL) != "", a.DeployContains != nil, deployCommit, a.Target)
	if err != nil {
		return todobook.Parked{}, err
	}
	e := &todobook.ParkEvidence{Kind: "external_event", Target: target, Wake: a.Reason, NextActor: todobook.NextActorExternal,
		URL: strings.TrimSpace(a.URL), PREvent: strings.TrimSpace(a.PREvent), Deploy: a.DeployContains}
	if a.Watch != nil {
		e.Kind, e.Watch, e.URL, e.PREvent, e.Deploy = "watch", a.Watch, "", "", nil
	}
	if strings.TrimSpace(a.Until) == "" {
		a.Until = defaultAgentWait.String()
	}
	return readParkInput(a.Reason, a.Until, todobook.ParkExternalEvent, e, now, false, deployAdmission)
}

// waitUntilWorkerBound reports whether machine/session is an active execution Agent of t.
func (s *Service) waitUntilWorkerBound(t todobook.Todo, machine, session string) bool {
	for _, a := range t.Agents {
		if s.canonical(a.MachineID) == machine && a.SessionID == session && a.Active() && a.Source != sourceLeader {
			return true
		}
	}
	return false
}

func classifyAgentWaitPark(s *Service, t todobook.Todo, p *todobook.TaskReview, machine, session string, now time.Time) int {
	callerBound := s.waitUntilWorkerBound(t, machine, session)
	if p.AgentWait == nil {
		return taskapp.ClassifyAgentWaitPark(false, false, callerBound, false, "", time.Time{}, p.Until, now, false, p.WatchStopped)
	}
	ownerMachine := s.canonical(p.AgentWait.Machine)
	return taskapp.ClassifyAgentWaitPark(true, ownerMachine == machine && p.AgentWait.Session == session, callerBound,
		!s.waitUntilWorkerBound(t, ownerMachine, p.AgentWait.Session),
		p.AgentWait.Outcome, p.AgentWait.WakeSentAt, p.Until, now, p.AgentWait.Fallback, p.WatchStopped)
}

func (s *Service) admitAgentWait(ctx context.Context, t todobook.Todo, p todobook.Parked, w *todobook.AgentWaitState, now time.Time, supersedeAt time.Time) error {
	var target todobook.ParkTarget
	var targetErr error
	if p.Evidence.IsScheduledRecheck() {
		target, targetErr = s.resolveParkTarget(ctx, t, p.Evidence)
		if targetErr != nil {
			return targetErr
		}
	}

	out, changed, err := s.book().ParkForAgent(ctx, t.ID, now, p, supersedeAt, t, w, agentWaitBookHost{s: s, target: target}, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, t.ID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		return err
	}
	if !changed {
		return errors.New("the task already has another wait, review or released worker; no new wait was registered")
	}
	on := strings.TrimSpace(p.Evidence.Target)
	if on == "" {
		on = p.Reason
	}
	if _, err := s.editTodo(ctx, t.ID, db.TodoEdit{WaitingKind: new(db.WaitingKindExternal), WaitingOn: new(clipOneLine(on, 500))}); err != nil {
		s.logf("wait_until: task %s: set coarse waiting state: %v", t.ID, err)
	}
	if _, err := s.changeTaskRuntime(ctx, t.ID, func(_ *todobook.Todo, f stages.Follower) (bool, error) {
		return s.stages().WaitFor(ctx, t.ID, assistantwire.TaskWaitState{
			WaitingOn: assistantwire.WaitExternal,
			Target:    assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetURL, Ref: p.Evidence.URL, Summary: p.Evidence.Target},
			Reason:    p.Reason,
			Until:     p.Until,
		}, now, f)
	}); err != nil {
		s.logf("wait_until: task %s: set runtime waiting phase: %v", t.ID, err)
	}
	return nil
}

func (s *Service) restoreAgentWaitTodo(ctx context.Context, t todobook.Todo, r *todobook.TaskReview) {
	w := r.AgentWait
	if w == nil {
		return
	}
	kind, on := w.PreviousKind, w.PreviousOn
	if _, err := s.editTodo(ctx, t.ID, db.TodoEdit{WaitingKind: &kind, WaitingOn: &on}); err != nil {
		s.logf("wait_until: task %s: restore waiting state: %v", t.ID, err)
	}
	if _, err := s.changeTaskRuntime(ctx, t.ID, func(_ *todobook.Todo, f stages.Follower) (bool, error) {
		return s.stages().EndWait(ctx, t.ID, r.Until, f)
	}); err != nil {
		s.logf("wait_until: task %s: clear runtime waiting phase: %v", t.ID, err)
	}
}

func clipOneLine(s string, n int) string { return clip(oneLine(s), n) }

func latestAgentWaitReview(t todobook.Todo) *todobook.TaskReview {
	if t.Supervision == nil || len(t.Supervision.Reviews) == 0 {
		return nil
	}
	r := &t.Supervision.Reviews[len(t.Supervision.Reviews)-1]
	if r.AgentWait == nil || r.AgentWait.Outcome == todobook.AgentWaitCancelled {
		return nil
	}
	return r
}

// cancelAgentWaitOnWork retires a wait when the worker resumes for a reason other than the hub's own wake. The
// caller has already observed a new turn; late command/PR results must not interrupt that newer work.
func (s *Service) cancelAgentWaitOnWork(ctx context.Context, t todobook.Todo) {
	if t.Supervision == nil || t.Supervision.State != todobook.ReviewParked {
		return
	}
	p := t.Supervision.Parking()
	if p == nil || p.AgentWait == nil || p.AgentWait.Outcome != "" || !p.AgentWait.WakeSentAt.IsZero() {
		return
	}
	out, changed, err := s.book().CancelAgentWaitOnWork(ctx, t.ID, p.At, time.Now().UTC(), s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, t.ID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		s.logf("wait_until: task %s: cancel superseded wait: %v", t.ID, err)
		return
	}
	if !changed {
		return
	}
	s.restoreAgentWaitTodo(ctx, t, p)
	s.startAgentWaitSweep(ctx, time.Now())
}

// interceptAgentWaitReview turns a provider's ordinary "condition met, supervisor review" signal into a worker wake.
// The durable outcome is committed before the signal is dropped, so a restart performs the same wake once.
func (s *Service) interceptAgentWaitReview(g supervisequeue.Signal) bool {
	if g.Kind != supervisequeue.SigReview || g.Todo == "" {
		return false
	}
	t, ok := s.book().Now(g.Todo)
	if !ok || t.Supervision == nil || t.Supervision.State != todobook.ReviewPending {
		return false
	}
	r := latestAgentWaitReview(t)
	if r == nil || r.AgentWait == nil || r.AgentWait.Outcome == todobook.AgentWaitFailed || r.AgentWait.Outcome == todobook.AgentWaitCancelled || r.AgentWait.Fallback || !r.AgentWait.WakeSentAt.IsZero() {
		return false
	}
	if !todobook.AgentWaitConditionMet(t, r) {
		return false
	}
	// The sweep owns the durable outcome and wake. Provider paths can hold to-do or ledger locks here, so this
	// interception remains a read-only predicate; repeated provider signals stay suppressed until the wake commits.
	return true
}

// sweepAgentWaits performs timeout fan-out and retries the exact worker wake without holding the supervision lock
// across a node RPC. It runs from the existing minute watch, so no model call and no new scheduler is involved.
func (s *Service) startAgentWaitSweep(ctx context.Context, now time.Time) {
	if ctx.Err() != nil || s.tasks.judging.Stopped() {
		return
	}
	s.supervise.mu.Lock()
	if s.supervise.stopped || s.stopping.Load() || !s.agentWaitSweep.TryLock() {
		s.supervise.mu.Unlock()
		return
	}
	s.agentWaitWg.Add(1)
	s.supervise.mu.Unlock()
	go func() {
		defer s.agentWaitWg.Done()
		defer s.agentWaitSweep.Unlock()
		s.tasks.judging.RunTimeout(context.WithoutCancel(ctx), "", 5*time.Minute, func(bounded context.Context) { s.sweepAgentWaits(bounded, now) })
	}()
}

func (s *Service) sweepAgentWaits(ctx context.Context, now time.Time) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}
	if err := dc.RecoverBackground(ctx, s.store()); err != nil {
		s.logf("background wait recovery: %T", err)
	}
	tasks := s.book().PendingAgentWaits(now)
	for _, t := range tasks {
		r := todobook.PendingAgentWaitReview(t, now)
		if r == nil {
			continue
		}
		w := r.AgentWait
		if !s.waitUntilWorkerBound(t, s.canonical(w.Machine), w.Session) {
			if outcome, changed, err := s.finishAgentWait(ctx, t.ID, r.At, now, taskapp.SupersededAgentWaitOutcome(r.Until, now)); err == nil && changed {
				s.restoreAgentWaitTodo(ctx, t, r)
				if w.NotifySupervisor {
					s.notifyLinkedAgentWait(t, r, outcome, now)
				}
			}
			continue
		}
		if (w.Outcome == todobook.AgentWaitHit || w.Outcome == todobook.AgentWaitDeploySkipped) && !w.WakeSentAt.IsZero() {
			_, _, _ = s.finishAgentWait(ctx, t.ID, r.At, now, "")
			s.restoreAgentWaitTodo(ctx, t, r)
			continue
		}
		hit, skip := dc.BackgroundSweepHit(ctx, s.store(), w.Outcome == "" && w.Background != "", t.ID, t.Supervision.Supervisor, w.ID, w.Background, r.Until, s.logf)
		if skip {
			continue
		}
		if w.Outcome == "" && (hit || w.Background == "" && todobook.AgentWaitConditionMet(t, r)) {
			out, changed, err := s.book().HitAgentWait(ctx, t.ID, r.At, w.ID, s.supervisionDB(), s.todoDB() != nil)
			if err == nil && changed {
				s.ledgerCommitEffects(ctx, t.ID, out)
				s.notifyLedgerProgress(out.Progress())
			}
			if err != nil {
				s.logf("wait_until: task %s: record condition hit: %v", t.ID, err)
				continue
			} else if !changed {
				continue
			}
			w.Outcome = todobook.AgentWaitHit
		}
		if w.Outcome == "" && !now.Before(r.Until) {
			out, _, err := s.book().TimeoutAgentWait(ctx, t.ID, r.At, now, s.supervisionDB(), s.todoDB() != nil)
			if err == nil {
				s.ledgerCommitEffects(ctx, t.ID, out)
				s.notifyLedgerProgress(out.Progress())
			}
			if err != nil {
				s.logf("wait_until: task %s: record timeout: %v", t.ID, err)
			}
			continue
		}
		if w.Outcome == "" || w.Fallback || !w.Due(now) {
			continue
		}
		key := t.ID + "\x00" + r.At.UTC().Format(time.RFC3339Nano)
		lock, _ := s.agentWaitWakeLocks.LoadOrStore(key, &sync.Mutex{})
		mu := lock.(*sync.Mutex)
		if !mu.TryLock() {
			continue
		}
		func() {
			defer mu.Unlock()
			current, ok := s.book().Now(t.ID)
			latest := todobook.AgentWaitReviewAt(current.Supervision, r.At)
			if !ok || latest == nil || latest.AgentWait == nil || latest.AgentWait.ID != w.ID || latest.AgentWait.Outcome != w.Outcome || !latest.AgentWait.WakeSentAt.IsZero() || latest.AgentWait.Fallback || !latest.AgentWait.Due(now) {
				return
			}
			r = latest
			w = r.AgentWait
			if err := s.sendAgentWaitWake(ctx, t, r); err != nil {
				refused := errors.Is(err, schedule.ErrWakeRefused)
				fallback := refused || !errors.Is(err, errAgentWaitTransient)
				out, _, uerr := s.book().FailAgentWake(ctx, t.ID, r.At, now, clip(err.Error(), 500), refused, s.supervisionDB(), s.todoDB() != nil)
				if uerr == nil {
					s.ledgerCommitEffects(ctx, t.ID, out)
					s.notifyLedgerProgress(out.Progress())
				}
				if uerr != nil {
					s.logf("wait_until: task %s: record wake failure: %v", t.ID, uerr)
				}
				var re *rpc.Error
				if !w.DialogNotified && errors.As(err, &re) && re.Code == screen.DialogOpen {
					g := supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportBlocked,
						Key: "wait-until-dialog@" + r.At.UTC().Format(time.RFC3339Nano), Machine: w.Machine, Session: w.Session,
						Detail: i18n.T(s.lang(ctx), "assistant-wait_until.dialog_pending", i18n.Args{"agent": w.Session, "outcome": w.Outcome, "detail": re.Message})}
					if s.signalReplacing(nil, g) {
						out, _, uerr := s.book().NoteWaitDialog(ctx, t.ID, r.At, s.supervisionDB(), s.todoDB() != nil)
						if uerr == nil {
							s.ledgerCommitEffects(ctx, t.ID, out)
							s.notifyLedgerProgress(out.Progress())
						}
						if uerr != nil {
							s.logf("wait_until: task %s: record dialog notice: %v", t.ID, uerr)
						}
					}
				}
				if fallback {
					s.agentWaitSupervisorFallback(ctx, t.ID, r.At, err)
				}
				return
			}
			outcome := w.Outcome
			if outcome == todobook.AgentWaitHit || outcome == todobook.AgentWaitDeploySkipped {
				_, changed, err := s.finishAgentWait(ctx, t.ID, r.At, now, "")
				if err != nil {
					s.logf("wait_until: task %s: record hit wake: %v", t.ID, err)
					return
				}
				if changed {
					s.restoreAgentWaitTodo(ctx, t, r)
					if w.NotifySupervisor {
						s.notifyLinkedAgentWait(t, r, outcome, now)
					}
				}
				return
			}
			out, wakeCommitted, err := s.book().ConfirmAgentWake(ctx, t.ID, r.At, now, outcome, s.supervisionDB(), s.todoDB() != nil)
			if err == nil && wakeCommitted {
				s.ledgerCommitEffects(ctx, t.ID, out)
				s.notifyLedgerProgress(out.Progress())
			}
			if err != nil {
				s.logf("wait_until: task %s: record %s wake: %v", t.ID, outcome, err)
				return
			}
			if wakeCommitted {
				s.restoreAgentWaitTodo(ctx, t, r)
				if w.NotifySupervisor {
					s.notifyLinkedAgentWait(t, r, outcome, now)
				}
			}
			if outcome == todobook.AgentWaitFailed {
				s.signal(supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: "wait-until-failed@" + r.At.UTC().Format(time.RFC3339Nano),
					Detail: "The Agent-owned condition watch failed repeatedly after " + r.At.UTC().Format(time.RFC3339) + ": " + w.Failure})
			}
		}()
	}
}

func (s *Service) finishAgentWait(ctx context.Context, id string, at time.Time, now time.Time, defaultOutcome string) (string, bool, error) {
	out, outcome, changed, err := s.book().FinishAgentWait(ctx, id, at, now, defaultOutcome, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
	}
	return outcome, changed, err
}

var errAgentWaitTransient = errors.New("agent wake is not deliverable yet")

func (s *Service) sendAgentWaitWake(ctx context.Context, t todobook.Todo, r *todobook.TaskReview) error {
	w := r.AgentWait
	c, sid, ok := s.resolveTaskSession(ctx, w.Machine, w.Session)
	if !ok {
		return fmt.Errorf("%w: session %s is not listed", errAgentWaitTransient, short(w.Session))
	}
	c.MachineID, c.SessionID = w.Machine, sid
	live, stopped := liveTaskAgents([]proto.Session{c})
	outcome := w.Outcome
	text := taskapp.AgentWaitWakeText(r.Reason, outcome, w.Failure)
	if outcome == todobook.AgentWaitDeploySkipped {
		text = i18n.T(s.lang(ctx), "assistant-review_conflict.deploy_wake", i18n.Args{"evidence": w.Failure})
	}
	msgID := waitUntilMessageID(t.ID, r)
	if len(live) > 0 {
		am, ok := s.device(ctx, w.Machine)
		if !ok || !am.Reachable {
			return fmt.Errorf("%w: computer is offline", errAgentWaitTransient)
		}
		if err := schedule.SendAgentWaitWake(withLiveHistoryRead(ctx), s, c, msgID, text, w.LastError != "" || w.Background != ""); err != nil {
			return schedule.WrapAgentWaitWakeError(err, errAgentWaitTransient)
		}
		s.progressMade(w.Machine, sid, time.Now())
		return nil
	}
	if stopped.SessionID == "" {
		return fmt.Errorf("%w: no usable agent session", errAgentWaitTransient)
	}
	if err := eventMayResume(stopped); err != nil {
		return err
	}
	am, ok := s.device(ctx, w.Machine)
	if !ok || !am.Reachable {
		return fmt.Errorf("%w: computer is offline", errAgentWaitTransient)
	}
	self := t.Origin
	if self == "" && t.Supervision != nil {
		self = t.Supervision.Supervisor
	}
	why := cleanWhy("wait_until " + outcome + ": " + r.Reason)
	if err := s.resumeAllowed(ctx, self, am, stopped, why, nil, todobook.NewResumeReview()); err != nil {
		return err
	}
	params := map[string]any{"session_id": sid, "text": text, "client_msg_id": msgID}
	_, err := s.resumeAndSend(ctx, self, am, stopped, params, why, text, "", nil)
	return err
}

// notifyLinkedAgentWait copies a terminal result of an adopted supervisor park to the supervisor. The review At and
// outcome make the signal key stable across sweep retries; ordinary worker-owned waits stay silent as before.
func (s *Service) notifyLinkedAgentWait(t todobook.Todo, r *todobook.TaskReview, outcome string, now time.Time) {
	w := r.AgentWait
	s.signal(supervisequeue.Signal{
		Todo: t.ID, Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportBlocked,
		Machine: w.Machine, Session: w.Session, At: now,
		Key:    "agent-wait-linked@" + r.At.UTC().Format(time.RFC3339Nano) + "@" + outcome,
		Detail: "The Agent wait linked to your park ended (" + outcome + "): " + oneLine(r.Reason),
	})
}

func (s *Service) agentWaitSupervisorFallback(ctx context.Context, id string, at time.Time, wakeErr error) {
	g := supervisequeue.Signal{Todo: id}
	out, changed, claim, err := s.book().ClaimWaitFallback(ctx, id, at, time.Now().UTC(), clip(wakeErr.Error(), 500), s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
	}
	g.Detail = claim.Detail
	if claim.Kind != "" {
		g.Kind, g.Key = claim.Kind, claim.Key
	}
	if err == nil && changed && g.Kind != "" {
		s.signal(g)
	}
}

type agentWaitBookHost struct {
	s      *Service
	target todobook.ParkTarget
}

func (h agentWaitBookHost) VerifyTarget(cur todobook.Todo) error {
	return verifyParkTarget(cur, h.target)
}

func (h agentWaitBookHost) ClassifySupersede(cur todobook.Todo, prior *todobook.TaskReview, w *todobook.AgentWaitState, now time.Time) int {
	return classifyAgentWaitPark(h.s, cur, prior, w.Machine, w.Session, now)
}
