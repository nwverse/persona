package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The multi-role stage pipeline (docs/assistant/collaboration-roles.md, Labs: collaboration_roles): one ordered Postgres document per to-do; receipts satisfy the stage contract and never infer completion from silence.
const rolePipelineBodyMost = 64 << 10

func (s *Service) collaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	if !s.collaborationRolesEnabled(ctx) {
		return nil
	}
	profile, err := s.models().RoleSnapshot(ctx)
	if err != nil || profile == nil {
		return nil
	}
	return rolepipeline.Catalog(profile.Tiers, models.SuperviseRole)
}
func (s *Service) rolePipelineOn(ctx context.Context) bool {
	return s.settings(ctx).collaborationRolesOn()
}
func (s *Service) dispatchRolePipelineForTodo(ctx context.Context, todoID string) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || p == nil {
		return
	}
	if t, ok := s.todoNow(todoID); ok {
		s.dispatchRoleStage(ctx, t, p)
	}
}

// Standalone row reads have no projection pass to supply the session snapshot.
func (s *Service) hydrateTodoRolePipelines(ctx context.Context, list []listedTodo) error {
	if !s.rolePipelineOn(ctx) {
		return nil
	}
	_, err := s.todoFactsOf(ctx, list, s.location(ctx), s.todoViewNow())
	return err
}

func (s *Service) projectionPipelines(ctx context.Context, list []listedTodo) (map[string]*assistantwire.RolePipeline, error) {
	if !s.rolePipelineOn(ctx) {
		return nil, nil
	}
	gen := s.todos.gen.Load()
	host := rolePipelineStoreHost{s}
	loaded, missing := s.rolePipelines.CachedMany(todoQueuedPlanIDs(list))
	fresh, err := todolist.ReadPipelines(ctx, host.Store(), missing)
	if err != nil {
		return nil, err
	}
	for id, p := range fresh {
		// A late read may describe the previous owner of a deleted and reused ID.
		s.todos.mu.RLock()
		if gen == s.todos.gen.Load() && s.todos.todos[id] != nil {
			host.SetCached(id, p)
		}
		s.todos.mu.RUnlock()
		loaded[id] = p
		if current := host.Cached(id); current != nil {
			host.ScheduleTimeout(ctx, id, current)
			// Expired seats can settle synchronously.
			loaded[id] = host.Cached(id)
		}
	}
	return loaded, ctx.Err()
}

func (s *Service) projectRolePipelines(ctx context.Context, list []listedTodo, facts []projection.Facts, runs todoRunInputs, now time.Time) error {
	loaded, err := s.projectionPipelines(ctx, list)
	if err != nil {
		return err
	}
	superseded := s.todoSupersededFor(list, now)
	for i := range list {
		id := list[i].ID
		if _, ok := superseded[id]; !ok {
			continue
		}
		p := loaded[id]
		if p == nil || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
			continue
		}
		snap := list[i].Todo
		if !s.todoStillSameFailedStart(id, snap) {
			continue // the list snapshot names a failure that was reopened or replaced
		}
		res := s.syncRolePipelineTaskReview(ctx, snap, rolepipeline.TaskReviewSuperseded, "", now)
		if res.Changed && !s.todoStillSameFailedStart(id, snap) {
			s.syncRolePipelineTaskReview(ctx, snap, rolepipeline.TaskReviewReopened, "", now)
		}
		if fresh := s.loadMissingRolePipelines(ctx, []string{id}); fresh[id] != nil {
			loaded[id] = fresh[id]
			s.rolePipelines.SetCached(id, fresh[id])
		}
	}
	for i := range list {
		p := loaded[list[i].ID]
		if p == nil {
			list[i].RolePipeline = nil
			continue
		}
		t := list[i].Todo
		tf := s.rolePipelineTaskFactsWith(ctx, t, list[i].Ask, list[i].decisionHidden(), now)
		_, tf.Superseded = superseded[list[i].ID]
		list[i].RolePipeline = todolist.PipelineSummary(p, tf, facts[i].Agents, runs.sessions, now)
	}
	return ctx.Err()
}

func (s *Service) todoStillSameFailedStart(id string, snap Todo) bool {
	cur, ok := s.todoNow(id)
	return ok && cur.StartError != "" && cur.StartError == snap.StartError && !cur.Cancelled() && cur.DoneAt != nil && snap.DoneAt != nil && cur.DoneAt.Equal(*snap.DoneAt) && cur.UpdatedAt.Equal(snap.UpdatedAt)
}

// loadMissingRolePipelines reads and caches the persisted rows for ids, at most one batch query.
func (s *Service) loadMissingRolePipelines(ctx context.Context, ids []string) map[string]*assistantwire.RolePipeline {
	return rolepipeline.LoadMissing(ctx, rolePipelineStoreHost{s}, ids)
}

// loadRolePipeline reads the cached document, or the store row once; a missing document is (nil, nil).
func (s *Service) loadRolePipeline(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	return rolepipeline.Load(ctx, rolePipelineStoreHost{s}, todoID)
}

// rearmRolePipelineTimeouts restores persisted pending/running seat timers after a manager restart.
func (s *Service) rearmRolePipelineTimeouts(ctx context.Context) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	s.todos.mu.RLock()
	ids := make([]string, 0, len(s.todos.todos))
	for id := range s.todos.todos {
		ids = append(ids, id)
	}
	s.todos.mu.RUnlock()
	for id := range s.loadMissingRolePipelines(ctx, ids) {
		if p := s.rolePipelines.Cached(id); p != nil {
			rolepipeline.ScheduleReceiptNudge(ctx, s.roleLinks(id), p)
		}
	}
}

// saveRolePipeline writes with compare-and-set on expected revision and returns the new revision.
func (s *Service) saveRolePipeline(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.Save(ctx, rolePipelineStoreHost{s}, p, expected, now)
}
func (s *Service) deleteRolePipeline(ctx context.Context, todoID string) {
	rolepipeline.Delete(ctx, rolePipelineStoreHost{s}, todoID)
}

// rolePipelineStoreHost adapts Service's cache and store for the pipeline persistence component.
type rolePipelineStoreHost struct{ s *Service }

func (h rolePipelineStoreHost) On(ctx context.Context) bool { return h.s.rolePipelineOn(ctx) }
func (h rolePipelineStoreHost) Store() rolepipeline.PipelineStore {
	st, _ := h.s.store().(rolepipeline.PipelineStore)
	return st
}
func (h rolePipelineStoreHost) Cached(todoID string) *assistantwire.RolePipeline {
	return h.s.rolePipelines.Cached(todoID)
}
func (h rolePipelineStoreHost) SetCached(todoID string, p *assistantwire.RolePipeline) {
	h.s.rolePipelines.SetCached(todoID, p)
}
func (h rolePipelineStoreHost) PutCachedIfAbsent(todoID string, p *assistantwire.RolePipeline) {
	h.s.rolePipelines.PutCachedIfAbsent(todoID, p)
}
func (h rolePipelineStoreHost) DropCached(todoID string) {
	h.s.rolePipelines.DropCached(todoID)
}
func (h rolePipelineStoreHost) SaveCached(ctx context.Context, p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error) {
	return h.s.rolePipelines.SaveCached(p, expected)
}
func (h rolePipelineStoreHost) LoadMissing(ctx context.Context, ids []string) map[string]*assistantwire.RolePipeline {
	return rolepipeline.LoadMissing(ctx, h, ids)
}
func (h rolePipelineStoreHost) ScheduleTimeout(ctx context.Context, todoID string, p *assistantwire.RolePipeline) {
	rolepipeline.ScheduleSeatTimeout(ctx, h.s.roleLinks(todoID), p.Current, p)
}
func (h rolePipelineStoreHost) Changed(ctx context.Context) { h.s.todosChanged(ctx) }
func (h rolePipelineStoreHost) Logf(format string, args ...any) {
	h.s.logf(format, args...)
}

// createRolePipeline validates, stores and dispatches the first stage to the to-do's working agent.
func (s *Service) createRolePipeline(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.CreateDocument(ctx, s.rolePipelineManagerHost(), todo.ID, todo.Title, in, now)
}

// createRolePipelineDocument writes the durable pipeline without sending its first prompt.
func (s *Service) createRolePipelineDocument(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.CreateDocumentOnly(ctx, s.rolePipelineManagerHost(), todo.ID, todo.Title, in, now)
}
func (s *Service) applyRolePipelineReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return rolepipeline.ApplyPipelineReceipt(ctx, s.rolePipelineManagerHost(), todoID, in, expected, now)
}

// rolePipelineBlocksReview is true while a running pipeline has not passed its final contract.
func (s *Service) rolePipelineBlocksReview(ctx context.Context, t Todo) (bool, string) {
	return rolepipeline.BlocksReviewOperation(ctx, s.rolePipelineManagerHost(), t.ID)
}

type rolePipelineReportOutcome = rolepipeline.ReportOutcome
type rolePipelineReviewCommit = rolepipeline.ReviewCommit

// planRolePipelineReview computes the pure pipeline transition for a review and, when it dispatches a rework, the
// handoff intent committed with that same document revision.
func (s *Service) planRolePipelineReview(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time, withDispatch bool) (*rolePipelineReviewCommit, error) {
	return rolepipeline.PlanReviewOperation(ctx, s.rolePipelineManagerHost(), t.ID, verdict, note, checks, requestKey, now, withDispatch)
}

// preflightRolePipelineRework validates a supervisor rework against an existing pipeline before any review ledger or
// feed write. It is strictly read-only: no cache write, seat settlement or timer is started.
func (s *Service) preflightRolePipelineRework(ctx context.Context, t Todo, note string, checks []assistantwire.ReviewCheck, now time.Time) error {
	return rolepipeline.CheckPreflightRework(ctx, s.rolePipelineManagerHost(), t.ID, note, checks, now)
}

// preflightUserCheckFeedbackPipeline validates owner feedback on a user_check task before any write.
func (s *Service) preflightUserCheckFeedbackPipeline(ctx context.Context, t Todo, note string, now time.Time) (bool, error) {
	return s.preflightUserCheckFeedbackPipelineRequest(ctx, t, note, "", now)
}
func (s *Service) preflightUserCheckFeedbackPipelineRequest(ctx context.Context, t Todo, note, requestKey string, now time.Time) (bool, error) {
	return rolepipeline.PreflightUserCheckFeedbackRequest(ctx, s.rolePipelineManagerHost(), t.ID, note, requestKey, now)
}

// syncRolePipelineTaskReview makes task_review (and task lifecycle closure) authoritative over the pipeline.
func (s *Service) syncRolePipelineTaskReview(ctx context.Context, t Todo, verdict, note string, now time.Time) rolepipeline.TaskReviewSync {
	res, err := s.syncRolePipelineTaskReviewChecks(ctx, t, verdict, note, nil, now)
	if err != nil {
		s.logf("task %s: task_review pipeline sync: %v", t.ID, err)
	}
	return res
}

// syncRolePipelineTaskReviewChecks applies task_review to the pipeline with evidence.
func (s *Service) syncRolePipelineTaskReviewChecks(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, now time.Time) (rolepipeline.TaskReviewSync, error) {
	return s.syncRolePipelineTaskReviewRequest(ctx, t, verdict, note, checks, "", now)
}

// syncRolePipelineTaskReviewRequest applies task_review to the pipeline with evidence and an optional operation key.
func (s *Service) syncRolePipelineTaskReviewRequest(ctx context.Context, t Todo, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) (rolepipeline.TaskReviewSync, error) {
	return rolepipeline.SyncTaskReviewRequest(ctx, s.rolePipelineManagerHost(), t.ID, verdict, note, checks, requestKey, now)
}
func (s *Service) resumeRolePipeline(ctx context.Context, id string, trigger rolepipeline.ResumeTrigger, now time.Time) {
	rolepipeline.ResumePipelineWithTodo(ctx, s.rolePipelineManagerHost(), id, trigger, now, s.todoNow,
		func(t Todo) rolepipeline.TaskFacts { return s.rolePipelineTaskFacts(ctx, t, now) },
		func(t Todo) []proto.Session { return s.taskAgents(ctx, t) })
}
func resumeRolePipelineAfterUserAction(ctx context.Context, s *Service, id string, delivered bool) {
	if !delivered {
		return
	}
	s.resumeRolePipeline(ctx, id, rolepipeline.ResumeOnDecision, time.Now().UTC())
}
func resumeRolePipelineOnWorking(ctx context.Context, s *Service, id string) {
	s.resumeRolePipeline(ctx, id, rolepipeline.ResumeOnWorking, time.Now().UTC())
}

// finishRolePipelineReviewCommit releases superseded seats, updates the cache after a transactional commit and runs
// the prepared handoff or send. A routing failure is returned so callers never report an unrouted rework as success.
func (s *Service) finishRolePipelineReviewCommit(ctx context.Context, t Todo, commit *rolePipelineReviewCommit, saved *assistantwire.RolePipeline) error {
	return rolepipeline.FinishReviewCommit(ctx, s.rolePipelineManagerHost(), t.ID, commit, saved)
}

// markRolePipelineReview moves the supervision ledger to pending_review and wakes the supervisor.
func (s *Service) markRolePipelineReview(ctx context.Context, t Todo, p *assistantwire.RolePipeline, now time.Time) error {
	if t.Supervision == nil || t.Supervision.Supervisor == "" {
		return nil
	}
	if p == nil || p.State != assistantwire.RolePipelinePendingReview || !rolepipeline.FinalPassed(p) {
		return rolepipeline.ErrConflict
	}
	var guardErr error
	guard := func(current Todo) bool {
		if current.DoneAt != nil || current.Supervision == nil || current.Supervision.Round != t.Supervision.Round ||
			current.Supervision.Supervisor != t.Supervision.Supervisor {
			guardErr = rolepipeline.ErrConflict
			return false
		}
		live, err := rolepipeline.LoadReadOnly(ctx, rolePipelineStoreHost{s}, t.ID)
		if err != nil {
			guardErr = fmt.Errorf("check the final pipeline receipt: %w", err)
			return false
		}
		if live == nil || !live.CreatedAt.Equal(p.CreatedAt) || live.Revision != p.Revision || live.ReworkRounds != p.ReworkRounds ||
			live.State != assistantwire.RolePipelinePendingReview || !rolepipeline.FinalPassed(live) {
			guardErr = rolepipeline.ErrConflict
			return false
		}
		return true
	}
	v, changed, err := s.updateSupervisionGuarded(ctx, t.ID, guard, func(v *Supervision) bool {
		if v.State == reviewAccepted || v.State == reviewCancelled || taskapp.OwnerDecisionHeld(v.State) ||
			v.Waits != nil && (v.Waits.InteractionID != "" || taskapp.PendingOwnerQuestion(t.ID, s.pendingQuestions())) {
			return false
		}
		if park := v.parking(); park != nil && park.Evidence != nil && park.Evidence.Kind == "watch" {
			return false
		}
		if v.State == reviewPending && v.Waits == nil {
			return false
		}
		v.State, v.Waits, v.ResumedAt = reviewPending, nil, nil
		return true
	}, db.TodoSupervisionGuard{Pipeline: &db.TodoRolePipelineWrite{ExpectedRevision: p.Revision}})
	if errors.Is(err, db.ErrTodoRolePipelineConflict) {
		rolePipelineStoreHost{s}.DropCached(t.ID)
		return rolepipeline.ErrConflict
	}
	if err != nil {
		return fmt.Errorf("save the collaboration pipeline review: %w", err)
	}
	if guardErr != nil {
		return guardErr
	}
	if v.State != reviewPending || v.Waits != nil {
		return rolepipeline.ErrConflict
	}
	if changed {
		s.todosChanged(ctx)
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: fmt.Sprintf("role-pipeline:%s:%d", t.ID, p.Revision),
			Detail: "Collaboration pipeline: the final stage passed; review the result with task_review.", At: now})
	}
	return nil
}

// recordRoleStageProgress keeps the task card working after an intermediate stage or rework dispatch.
func (s *Service) recordRoleStageProgress(ctx context.Context, t Todo, machine, session, note string, now time.Time) error {
	if err := s.recordTaskRuntimeReport(ctx, t, machine, session, upReportProgress, assistantwire.TaskPhaseWorking, nil, "", nil, now); err != nil {
		return err
	}
	s.noteProgress(ctx, t.ID, TaskProgress{Kind: upReportProgress, Text: clip(oneLine(note), 200), At: now.UTC(),
		machine: s.canonical(machine), session: session})
	return nil
}
func (s *Service) bindRoleStageSession(ctx context.Context, todoID string, session assistantwire.RolePipelineStageSession, now time.Time) {
	rolepipeline.BindSessionOperation(ctx, s.rolePipelineManagerHost(), todoID, session, now)
}

// Resolve once, before deciding whether the existing session can take this stage.
func (s *Service) resolveRoleWorker(ctx context.Context, t Todo, d assistantwire.LaunchDraftInput, confirmed *PlanTask) (assistantwire.ResolvedLaunchWire, *models.TierPick, error) {
	ctx = s.withVisitorOrigin(ctx, t.Origin)
	ceiling, source := s.callerCapabilityCeiling(ctx, s.conversationMachine(ctx, t.Origin, ""), t.Origin, true)
	var fit models.StartAgent
	resolved, pick, err := s.models().ResolveTaskPlacement(ctx, models.LaunchResolveReq{OutAgent: &fit, Draft: d, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true, Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: source, Outbound: "allowed"}})
	if err != nil {
		return resolved, nil, err
	}
	if !d.ReadonlyWork && d.LegacyPermissionMode != "" && (resolved.EffectiveLegacyMode() != d.LegacyPermissionMode || !fit.SupportsPermissionMode(d.LegacyPermissionMode) || resolved.Capability == "readonly") {
		return resolved, nil, permconfirm.ErrExecutionPermissionChanged
	}
	if confirmed != nil {
		m, ok := s.device(ctx, d.Machine)
		if !ok {
			return resolved, nil, permconfirm.ErrExecutionPermissionChanged
		}
		if err := s.checkReplacement(ctx, confirmed, m, resolved, fit, d.Workdir); err != nil {
			return resolved, nil, err
		}
	}
	if pick != nil && pick.QuotaBlocked {
		return resolved, nil, errors.New(pick.QuotaNote)
	}
	return resolved, pick, nil
}
func (s *Service) startRoleWorker(ctx context.Context, t Todo, resolved assistantwire.ResolvedLaunchWire, pick *models.TierPick, confirmed *PlanTask, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
	params := map[string]any{"prompt": s.withRoleInstruction(ctx, resolved.Runtime, prompt, pick), "tab_name": localTabName(title), "cwd": resolved.Workdir}
	if key != "" {
		params["idempotency_key"] = key
	}
	if resolved.Capability == "readonly" {
		params["readonly"] = true
	}
	if pick != nil && pick.Tier.Orchestrator != (proto.OrchestratorConfig{}) {
		params["orchestrator"] = pick.Tier.Orchestrator
	}
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	c, err := s.startResolved(startCtx, resolved, params, launchCustodyMeta{ParentKind: db.CustodyParentConversation, ParentSession: supervisorOf(t), Origin: "role-stage", TodoID: t.ID, confirmed: confirmed})
	if err == nil && c.SessionID == "" && key == "" {
		err = errors.New("no session was started")
	}
	return c, err
}

// releaseRoleStageAgent unlinks the agent a finished stage ran on, leaving its terminal and worktree intact.
func (s *Service) releaseRoleStageAgent(ctx context.Context, todoID string, expected TodoAgent) error {
	machine, session := expected.MachineID, expected.SessionID
	if machine == "" || session == "" {
		return nil
	}
	s.todos.writing.Lock()
	t, _ := s.todoNow(todoID)
	var linked bool
	for _, a := range t.Agents {
		if a.MachineID == machine && a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil {
			linked = a.LinkedAt.Equal(expected.LinkedAt) && a.Source == expected.Source
			break
		}
	}
	if !linked {
		s.todos.writing.Unlock()
		return nil
	}
	if st := s.todoDB(); st != nil {
		if err := st.UnlinkTodoAgent(ctx, todoID, machine, session); err != nil {
			s.todos.writing.Unlock()
			return fmt.Errorf("unlink finished stage agent: %w", err)
		}
	}
	now := time.Now().UTC()
	s.todos.mu.Lock()
	if target := s.todos.todos[todoID]; target != nil {
		for i := range target.Agents {
			a := &target.Agents[i]
			if a.MachineID == machine && a.SessionID == session {
				a.ReleasedAt, a.DismissedAt = &now, &now
				break
			}
		}
		target.UpdatedAt = now
	}
	key := [2]string{machine, session}
	if s.todos.activeBySession[key] == todoID {
		delete(s.todos.activeBySession, key)
	}
	s.todos.unlockMutated(todoID)
	s.todos.writing.Unlock()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	return nil
}

// dispatchParallelVerify starts one read-only session per seat at the locked upstream commit, releasing the writer.
func (s *Service) dispatchParallelVerify(ctx context.Context, todoID string, stageIndex int) {
	rolepipeline.DispatchParallelVerify(ctx, todoID, stageIndex, func(ctx context.Context) (*assistantwire.RolePipeline, error) { return s.loadRolePipeline(ctx, todoID) }, s.logf, s.rolePipelines.TryStart, s.rolePipelines.EndStart,
		func(ctx context.Context, p *assistantwire.RolePipeline) {
			if t, ok := s.todoNow(todoID); ok {
				rolepipeline.DispatchParallel(ctx, &roleLinkHost{personalHost: personalHost{s, t}}, p)
			}
		})
}

// Record the active producer before the seats release it, so rework follows this checkout.
func (h personalHost) Producer(ctx context.Context, p *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	return rolepipeline.ProducerStage(ctx, h.s.rolePipelineManagerHost(), h.t.ID, p)
}
func (h personalHost) StartSeat(ctx context.Context, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, ref assistantwire.RolePipelineStageSession, head string) (proto.Session, error) {
	return rolepipeline.StartSeatWorker(ctx, h.s.rolePipelineManagerHost(), h.t.ID, p, stage, ref, head)
}

// h.t is the snapshot taken before starting the seats. A session linked
// again during fan-out belongs to its new assignment.
func (h personalHost) ReleaseProducers(ctx context.Context) error {
	var errs []error
	for _, a := range h.t.Agents {
		if a.Source == "role-seat" || a.SessionID == "" || a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if err := h.s.releaseRoleStageAgent(ctx, h.t.ID, a); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
func (h personalHost) NextStage(ctx context.Context, p *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) {
	if err := h.Advance(ctx, p, decision, now); err != nil {
		h.Logf("task %s: follow up verification seats: %v", h.t.ID, err)
	}
}

// roleStageMessage is the compact handoff an advancing stage receives on an existing or newly started Agent.
func (s *Service) roleStageMessage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) string {
	return rolepipeline.StageMessage(p, stageIndex, string(s.lang(ctx)), t.Title, t.Notes)
}

// dispatchRoleStage sends the current stage's prompt to the to-do's working agent. No agent yet is not an error: the
// document is durable and the app shows the stage waiting. The agent reports back through report_to_supervisor.
func (s *Service) dispatchRoleStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline) error {
	return rolepipeline.DispatchStage(ctx, s.rolePipelineManagerHost(), t.ID, p)
}
func rolePipelineAgent(t Todo) (TodoAgent, bool) {
	for i := len(t.Agents) - 1; i >= 0; i-- {
		a := t.Agents[i]
		if a.Source != "role-seat" && a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a, true
		}
	}
	return TodoAgent{}, false
}

// rolePipelineReport feeds a report_to_supervisor receipt into an active pipeline and reports its outcome.
func (s *Service) rolePipelineReport(ctx context.Context, t Todo, machine, session, kind, head, artifactRef, verdict, summary string, findings, evidence []string, now time.Time) rolePipelineReportOutcome {
	return rolepipeline.HandleReport(ctx, personalHost{s, t}, machine, session, kind, head, artifactRef, verdict, summary, findings, evidence, now)
}

func (s *Service) rolePipelineRoutes() {
	rolepipeline.RegisterRoutes(s.rolePipelineRouteHost(), sanitizeOriginDeviceID)
}

func (s *Service) projectRolePipelineSummary(ctx context.Context, id string, now time.Time) *assistantwire.RolePipelineSummary {
	cfg, _ := s.settingsLastGood(ctx)
	list, err := s.collectTodoRows(ctx, false, map[string]bool{id: true}, zoneOf(cfg.Timezone))
	if err != nil || len(list) != 1 {
		return nil
	}
	p := s.projectTodoReads(ctx, list, now, s.todoSupersededFor(list, now), cfg, true, true)
	if p.err != nil || len(p.tasks) != 1 {
		return nil
	}
	return p.tasks[0].summary.RolePipeline
}

func (s *Service) rolePipelineRouteHost() *rolepipeline.RouteHostAdapter {
	return &rolepipeline.RouteHostAdapter{
		HandleTodoAndTaskFn: s.handleTodoAndTask,
		HandleFn:            func(pattern string, fn http.HandlerFunc) { s.handle(pattern, fn) },
		FullRoleFn:          fullRole,
		EnabledFn:           func(ctx context.Context) bool { return s.rolePipelineOn(ctx) },
		LoadFn:              s.loadRolePipeline,
		EnsureTodosLoadedFn: s.ensureTodosLoaded,
		TodoOpenFn: func(_ context.Context, id string) bool {
			t, ok := s.todoNow(id)
			return ok && t.DoneAt == nil && !t.Cancelled()
		},
		CreateDocumentFn: func(ctx context.Context, id string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
			return rolepipeline.RequireTodo(s.todoNow, id, func(t Todo) (*assistantwire.RolePipeline, error) {
				return s.createRolePipelineDocument(ctx, t, in, now)
			})
		},
		BeginPersonalFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
			return rolepipeline.RequireTodo(s.todoNow, id, func(t Todo) (*assistantwire.RolePipeline, error) { return s.beginPersonalStage(ctx, t, p, device) })
		},
		DispatchFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
			return rolepipeline.TodoResult(s.todoNow, id, func(t Todo) error { return s.dispatchRoleStage(ctx, t, p) }, nil)
		},
		MarkReviewFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
			return s.rolePipelineManagerHost().MarkReviewState(ctx, id, p, now)
		},
		SaveFn: s.saveRolePipeline,
		ReleaseSeatsFn: func(ctx context.Context, id string, seats []assistantwire.RolePipelineVerifySeat) {
			rolepipeline.ReleaseSeats(ctx, s.roleLinks(id), seats)
		},
		ApplyReceiptFn: s.applyRolePipelineReceipt,
		HotSwapFn:      s.hotSwapRole,
		ResumeFn: func(ctx context.Context, todoID string, now time.Time) (*assistantwire.RolePipeline, error) {
			return rolepipeline.Resume(ctx, s.rolePipelineManagerHost(), todoID, now)
		},
		CollaborationRolesFn: s.collaborationRoles,
		PersonalAgentsFn: func(ctx context.Context) []assistantwire.RolePersonalAgent {
			return rolepipeline.PersonalAgents(ctx, s.ext, "")
		},
		CurrentMachineFn: func(id string) string {
			t, _ := s.todoNow(id)
			if a, ok := rolePipelineAgent(t); ok && t.ID != "" {
				return a.MachineID
			}
			return ""
		},
		LangFn: func(ctx context.Context) string { return string(s.lang(ctx)) },
		TaskFactsFn: func(ctx context.Context, id string) rolepipeline.TaskFacts {
			t, _ := s.todoNow(id)
			return s.rolePipelineTaskFacts(ctx, t, time.Now().UTC())
		},
		AgentsFn: func(ctx context.Context, id string) []proto.Session {
			t, _ := s.todoNow(id)
			return s.taskAgentsIn(ctx, t, machineSessions{})
		},
		ProjectFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary {
			if sum := s.projectRolePipelineSummary(ctx, id, now); sum != nil {
				return sum
			}
			t, _ := s.todoNow(id)
			return rolepipeline.SummaryForTask(p, now, s.rolePipelineTaskFacts(ctx, t, now), func() []proto.Session { return s.taskAgentsIn(ctx, t, machineSessions{}) })
		},
		RetryStartFn: func(ctx context.Context, id string) (bool, error) {
			_, started, err := s.retryTaskStart(ctx, id, retryWith{by: "user"})
			return rolepipeline.RetryStartResult(started, err, errTaskNotRetryable, errTaskNotInPlan)
		},
		RedispatchKeyedFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, key string, now time.Time) error {
			return rolepipeline.RedispatchStageWithKey(ctx, s.rolePipelineManagerHost(), id, p, key, now)
		},
		NudgeReceiptFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
			return rolepipeline.NudgeReceiptFor(ctx, id, p, string(s.lang(ctx)), now, s.roleLinks(id), s.loadRolePipeline)
		},
		NotifySupervisorFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, key, note string, now time.Time) error {
			return rolepipeline.NotifySupervisorFor(ctx, id, p, key, note, now, string(s.lang(ctx)), func(id string) string { t, _ := s.todoNow(id); return supervisorOf(t) }, func(todoID, k, d string, at time.Time) error {
				sig := superviseSignal{Todo: todoID, Kind: sigReview, Key: k, Detail: d, At: at}
				return rolepipeline.SupervisorSignalResult(!s.interceptAgentWaitReview(sig) && s.signalReplacing(nil, sig))
			})
		},
		SkipReviewFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
			t, ok := s.todoNow(id)
			if !ok {
				return rolepipeline.ErrNotFound
			}
			if t.DoneAt != nil || t.Supervision == nil || !rolepipeline.SkipReviewAllowed(p) {
				return nil
			}
			_, _, err := s.updateSupervisionGuarded(ctx, id, func(cur Todo) bool { return cur.DoneAt == nil }, func(v *Supervision) bool {
				if v.State != reviewPending {
					return false
				}
				v.State = reviewAccepted
				v.PendingSince, v.Waits, v.ResumedAt, v.CardlessToldAt = nil, nil, nil, nil
				return true
			}, db.TodoSupervisionGuard{Pipeline: &db.TodoRolePipelineWrite{ExpectedRevision: p.Revision}})
			s.todosChanged(ctx)
			return err
		},
	}
}

func (s *Service) rolePipelineManagerHost() *rolepipeline.ManagerHostAdapter {
	var h *rolepipeline.ManagerHostAdapter
	h = &rolepipeline.ManagerHostAdapter{
		OnFn:   func(ctx context.Context) bool { return s.rolePipelineOn(ctx) },
		LoadFn: s.loadRolePipeline,
		LoadReadOnlyFn: func(ctx context.Context, id string) (*assistantwire.RolePipeline, error) {
			return rolepipeline.LoadReadOnly(ctx, rolePipelineStoreHost{s}, id)
		},
		SaveFn:  s.saveRolePipeline,
		LogfFn:  s.logf,
		TitleFn: func(id string) string { t, _ := s.todoNow(id); return t.Title },
		NotesFn: func(id string) string { t, _ := s.todoNow(id); return t.Notes },
		LangFn:  func(ctx context.Context) string { return string(s.lang(ctx)) },
		AgentFn: func(id string) (machine, session, agent, cwd string, ok bool) {
			t, present := s.todoNow(id)
			a, linked := rolePipelineAgent(t)
			return a.MachineID, a.SessionID, a.Agent, a.Cwd, present && linked
		},
		ConfirmedFn: func(ctx context.Context, id string, stage assistantwire.RolePipelineStage) (any, string, string, error) {
			if stage.ReadOnly {
				return nil, "", "", nil
			}
			t, ok := s.todoNow(id)
			if !ok {
				return nil, "", "", nil
			}
			confirmed, err := s.confirmedExecution(ctx, t)
			if err != nil {
				return nil, "", "", err
			}
			if confirmed != nil && dispatchcap.ReadonlyIntent(confirmed.Readonly, confirmed.Permission, confirmed.Capability) {
				confirmed = nil
			}
			mode, planCap := confirmed.replacementPermission()
			if confirmed == nil {
				if autoMode, autoCap := s.autonomousPlanStagePermission(ctx, t); autoMode != "" {
					return nil, autoMode, autoCap, nil
				}
				return nil, mode, planCap, nil
			}
			return confirmed, mode, planCap, nil
		},
		NonGitFn: func(ctx context.Context, id string, worker any) bool {
			if confirmed, ok := worker.(*PlanTask); ok && confirmed != nil {
				return confirmed.Repo == ""
			}
			t, ok := s.todoNow(id)
			if !ok || t.PlanID == "" {
				return false
			}
			plan, i, err := s.findPlanAssignment(ctx, t, nil)
			return err == nil && plan != nil && plan.Tasks[i].Repo == ""
		},
		ResolveLaunchFn: func(ctx context.Context, id string, d assistantwire.LaunchDraftInput, worker any) (assistantwire.ResolvedLaunchWire, any, error) {
			t, ok := s.todoNow(id)
			if !ok {
				return assistantwire.ResolvedLaunchWire{}, nil, fmt.Errorf("task %s is not loaded", id)
			}
			confirmed, _ := worker.(*PlanTask)
			resolved, pick, err := s.resolveRoleWorker(ctx, t, d, confirmed)
			if err != nil {
				return resolved, nil, err
			}
			return resolved, pick, nil
		},
		ResolvedLaunchForFn: func(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
			return s.resolvedLaunchFor(context.Background(), machine, session)
		},
		ObservedModeFn: func(machine, session string) string {
			live, _ := s.nodeSession(machine, session)
			return live.PermissionMode
		},
		CheckWorkerModeFn: func(machine, session, mode, planCap string) error {
			if live, ok := s.nodeSession(machine, session); ok && !permconfirm.MatchesWorkerMode(mode, planCap, live.PermissionMode, true) {
				return permconfirm.ErrExecutionPermissionChanged
			}
			return nil
		},
		ApplyReceiptFn: func(ctx context.Context, id string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
			return rolepipeline.ApplyPipelineReceipt(ctx, h, id, in, expected, now)
		},
		NewWorktreeFn: func(ctx context.Context, id string, stageIndex int, machine, cwd string) (string, error) {
			wt, err := s.newWorktree(ctx, machine, cwd, fmt.Sprintf("role-%s-%d", short(id), stageIndex+1))
			return wt.Path, err
		},
		StartWorkerFn: func(ctx context.Context, id string, resolved assistantwire.ResolvedLaunchWire, pick, worker any, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
			t := rolepipeline.TodoResult(s.todoNow, id, func(t Todo) Todo { return t }, Todo{ID: id, Title: title})
			tierPick, _ := pick.(*models.TierPick)
			confirmed, _ := worker.(*PlanTask)
			return s.startRoleWorker(ctx, t, resolved, tierPick, confirmed, prompt, title, key)
		},
		DeliveryFn: func(id string) rolepipeline.DeliveryHost { return s.roleLinks(id) },
		DispatchFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
			return rolepipeline.DispatchStage(ctx, h, id, p)
		},
		UnknownFn:            sendUnknown,
		CollaborationRolesFn: s.collaborationRoles,
		MaxReworkRoundsFn:    func(ctx context.Context) int { return maxReworkRoundsOf(s.settings(ctx)) },
		ConnectorFn:          func() rolepipeline.Connector { return s.ext },
		BeginPersonalFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
			return rolepipeline.RequireTodo(s.todoNow, id, func(t Todo) (*assistantwire.RolePipeline, error) { return s.beginPersonalStage(ctx, t, p, "") })
		},
		ParallelDispatchFn: func(ctx context.Context, id string, stageIndex int) {
			go s.dispatchParallelVerify(context.WithoutCancel(ctx), id, stageIndex)
		},
		ResumePlanFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline) {
			rolepipeline.WithTodo(s.todoNow, id, func(t Todo) { s.resumeRolePlan(ctx, t, p) })
		},
		MarkReviewStateFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
			t, err := rolepipeline.RequireTodoLoaded(ctx, id, s.todoNow, s.ensureTodosLoaded, func() bool { return s.todoDB() != nil }, rolepipeline.ErrNotFound)
			if err != nil {
				return err
			}
			return s.markRolePipelineReview(ctx, t, p, now)
		},
		RedispatchFn: func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
			return rolepipeline.RedispatchStage(ctx, h, id, p, now)
		},
	}
	return h
}

// planInForce: p was started and is of the conversation that has t now. Only such a plan decides t's permission.
func planInForce(t Todo, p *TaskPlan) bool {
	return p.State == planStarted && rolepipeline.SamePlanOwner(p.Conversation, t.Origin, supervisorOf(t))
}

func matchPlanTask(todoID string, p *TaskPlan) (index int, named, clear bool) {
	return rolepipeline.MatchPlanTaskIndex(todoID, len(p.Tasks), func(i int) (string, string, bool) {
		return p.Tasks[i].TodoID, p.Tasks[i].ReservedTodoID, p.Tasks[i].Skipped
	})
}

// autonomousPlanStagePermission recovers bypassPermissions for a writable role stage after a writer that ran with it: when
// the plan in force for t asks for it, or t's conversation has full access and neither that plan nor a writer limits it.
func (s *Service) autonomousPlanStagePermission(ctx context.Context, t Todo) (string, string) {
	emitAgents := func(fn func(string, string)) {
		for _, a := range t.Agents {
			fn(a.MachineID, a.SessionID)
		}
	}
	host := s.rolePipelineManagerHost()
	if !rolepipeline.HasBypassWriterCustody(ctx, host, t.ID, emitAgents) {
		return "", ""
	}
	p, at, err := s.findPlanAssignment(ctx, t, nil)
	clear := true
	if p == nil && err == nil && t.PlanID != "" { // no started plan names t: its own may have reserved a task for it
		if p, err = s.loadPlan(ctx, t.PlanID); err == nil {
			at, _, clear = matchPlanTask(t.ID, p)
		}
	}
	if err != nil || !clear || p != nil && !planInForce(t, p) {
		return "", "" // unread, ambiguous, or a plan with no say over t: nothing is granted, not even inherited access
	}
	var task PlanTask // stays empty when no plan says anything about t
	if p != nil && at >= 0 {
		task = p.Tasks[at]
	}
	if !rolepipeline.CanGrantAutonomousBypass(task.Permission, task.Readonly, task.PermissionDeferred, task.Capability) {
		if ceiling, _ := s.callerCapabilityCeiling(ctx, s.conversationMachine(ctx, t.Origin, ""), t.Origin, true); ceiling != "full" ||
			rolepipeline.PlanTaskRestrictsWritePermission(task.Readonly, task.PermissionDeferred, task.Permission, task.Capability) || rolepipeline.HasRestrictedWriterCustody(ctx, host, t.ID, emitAgents) {
			return "", ""
		}
	}
	return proto.ModeBypass, "full"
}

func (s *Service) roleLinks(todoID string) *roleLinkHost {
	t, ok := s.todoNow(todoID)
	if !ok {
		t = Todo{ID: todoID}
	}
	return &roleLinkHost{personalHost: personalHost{s, t}}
}

// hotSwapRole changes the current stage's role in place, keeping its workspace and permission ceiling.
func (s *Service) hotSwapRole(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return rolepipeline.HotSwap(ctx, s.rolePipelineRouteHost(), todoID, in, now)
}

// personalHost runs one to-do's personal stage through the rolepipeline component.
type personalHost struct {
	s *Service
	t Todo
}

func (h personalHost) ConnectorTool(name string) bool { return h.s.ext.ConnectorTool(name) }
func (h personalHost) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	return h.s.ext.CallTool(ctx, machine, session, name, args, assistant)
}
func (h personalHost) Load(ctx context.Context) (*assistantwire.RolePipeline, error) {
	return h.s.loadRolePipeline(ctx, h.t.ID)
}
func (h personalHost) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.s.saveRolePipeline(ctx, p, expected, now)
}
func (h personalHost) On(ctx context.Context) bool { return h.s.rolePipelineOn(ctx) }
func (h personalHost) Title() string               { return h.t.Title }
func (h personalHost) Message(ctx context.Context, p *assistantwire.RolePipeline) string {
	return h.s.roleStageMessage(ctx, h.t, p, p.Current)
}
func (h personalHost) Send(ctx context.Context, name string, args json.RawMessage, device string) (proto.ToolResult, bool) {
	sid := cmp.Or(h.t.Origin, h.s.settings(ctx).Main)
	cc := h.s.connectorCallContext(ctx, sid)
	cc.OriginDeviceID = device
	ctx = connector.WithCallContext(connector.WithoutOwnerCaller(ctx), cc)
	if device != "" {
		ctx = connector.ConfirmEach(ctx)
	}
	return h.s.ext.CallTool(ctx, h.s.conversationMachine(ctx, sid, ""), sid, name, args, true)
}
func (h personalHost) Advance(ctx context.Context, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) error {
	if decision.WaitReview && h.t.Supervision != nil {
		return h.s.markRolePipelineReview(ctx, h.t, saved, now)
	}
	return rolepipeline.AdvanceStage(ctx, h.s.rolePipelineManagerHost(), h.t.ID, saved, decision, now)
}
func (h personalHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h personalHost) Lang(ctx context.Context) string { return string(h.s.lang(ctx)) }
func (h personalHost) TaskFactsFor(ctx context.Context) rolepipeline.TaskFacts {
	t, _ := h.s.todoNow(h.t.ID)
	return h.s.rolePipelineTaskFacts(ctx, t, time.Now().UTC())
}

func (h personalHost) StageSessions(ctx context.Context, _ *assistantwire.RolePipeline) ([]proto.Session, bool) {
	t, ok := h.s.todoNow(h.t.ID)
	if !ok {
		return nil, false
	}
	return h.s.taskAgentsIn(ctx, t, machineSessions{}), true
}

func (s *Service) beginPersonalStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
	return rolepipeline.ClaimTurn(ctx, personalHost{s, t}, p, device, assistantwire.RoleTurnID(randomHex(16)), time.Now())
}

func (s *Service) pollPersonalStages(ctx context.Context) {
	rolepipeline.PollPersonalTurns(ctx, s.rolePipelineOn(ctx), s.ext != nil, func(ctx context.Context) ([]string, error) {
		if st, ok := s.store().(interface {
			PersonalRolePipelineIDs(context.Context) ([]string, error)
		}); ok {
			return st.PersonalRolePipelineIDs(ctx)
		}
		return s.rolePipelines.PersonalTurnIDs(), nil
	}, s.ensureTodosLoaded, func(id string) bool { t, ok := s.todoNow(id); return ok && t.DoneAt == nil && !t.Cancelled() },
		func(ctx context.Context, id string) {
			if t, ok := s.todoNow(id); ok {
				rolepipeline.PollTurn(ctx, personalHost{s, t}, time.Now())
			}
		}, s.logf)
}

func (h personalHost) Call(ctx context.Context, machine, method string, params, out any) error {
	return h.s.call(ctx, machine, method, params, out)
}
func (h personalHost) CheckRecovered(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	if ss.ReadOnly {
		return nil
	}
	confirmed, err := h.s.confirmedExecution(ctx, h.t)
	if err != nil || confirmed == nil {
		return err
	}
	if ss.Cwd != taskRunDir(*confirmed) || string(ss.MachineID) != confirmed.Machine {
		return permconfirm.ErrExecutionPermissionChanged
	}
	sess, _ := h.s.nodeSession(string(ss.MachineID), string(ss.SessionID))
	return h.s.checkStartedPermission(ctx, confirmed, string(ss.MachineID), sess, true)
}

// Concurrent starts may add links after the task snapshot. Keep their exact assignment for late cleanup.
type roleLinkHost struct {
	personalHost
	linked sync.Map // [2]string -> TodoAgent
}

func (h *roleLinkHost) Link(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	return h.link(ctx, ss, "role-stage")
}
func (h *roleLinkHost) LinkSeat(ctx context.Context, ss assistantwire.RolePipelineStageSession) error {
	return h.link(managerhost.WithAgentStartTime(ctx, ss.At), ss, "role-seat")
}
func (h *roleLinkHost) link(ctx context.Context, ss assistantwire.RolePipelineStageSession, source string) error {
	a := TodoAgent{MachineID: string(ss.MachineID), SessionID: string(ss.SessionID), Source: source}
	err := h.s.linkTodoAgentMembership(ctx, h.t.ID, a.MachineID, a.SessionID, h.t.Title, ss.Cwd, ss.Agent, "", source, "", todoAgentLinkMode{linkedAt: &a.LinkedAt})
	if err == nil {
		h.linked.Store([2]string{a.MachineID, a.SessionID}, a)
	}
	return err
}
func (h *roleLinkHost) Release(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) {
	if a, ok := h.linked.Load([2]string{string(machine), string(session)}); ok {
		h.release(ctx, a.(TodoAgent))
		return
	}
	h.releaseSnapshot(ctx, machine, session)
}
func (h personalHost) releaseSnapshot(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) bool {
	for _, a := range h.t.Agents {
		if a.MachineID == string(machine) && a.SessionID == string(session) {
			h.release(ctx, a)
			return true
		}
	}
	return false
}
func (h personalHost) ReleaseSeat(ctx context.Context, seat assistantwire.RolePipelineVerifySeat) {
	// A sibling can finish linking after this report took its task snapshot.
	if !h.releaseSnapshot(ctx, seat.MachineID, seat.SessionID) && !seat.StartedAt.IsZero() {
		h.release(ctx, TodoAgent{MachineID: string(seat.MachineID), SessionID: string(seat.SessionID), Source: "role-seat", LinkedAt: seat.StartedAt})
	}
}
func (h personalHost) release(ctx context.Context, a TodoAgent) {
	if err := h.s.releaseRoleStageAgent(ctx, h.t.ID, a); err != nil {
		h.s.logf("task %s: %v", h.t.ID, err)
	}
}

func (s *Service) pollRoleDeliveries(ctx context.Context) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	now := time.Now().UTC()
	rolepipeline.PollPendingTodo(ctx, s.rolePipelines.Outstanding(), now, s.todoNow,
		func(t Todo) rolepipeline.TaskFacts { return s.rolePipelineTaskFacts(ctx, t, now) },
		func(ctx context.Context, id string, t Todo, p *assistantwire.RolePipeline, now time.Time) error {
			return rolepipeline.ReconcileDelivery(ctx, &roleLinkHost{personalHost: personalHost{s, t}}, p, now)
		},
		func(ctx context.Context, id string, now time.Time) error {
			return rolepipeline.ReconcileRecovery(ctx, s.rolePipelineRouteHost(), id, now)
		}, s.logf)
}

func (s *Service) rolePipelineTaskFacts(ctx context.Context, t Todo, now time.Time) rolepipeline.TaskFacts {
	var ask *todoAsk
	if a, ok := s.askCopy(t.ID); ok && decideAsk(&a) && a.AcceptedAt.IsZero() && !acceptAskStale(&a, t) && !acceptAskEnded(&a, t) && !ownerDecisionReturned(t.Supervision) {
		ask = &todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{Outcome: a.Outcome}}
	}
	facts := s.rolePipelineTaskFactsWith(ctx, t, ask, false, now)
	s.todos.mu.RLock()
	_, facts.Superseded = s.todos.supersededTargetLocked(&t, now)
	s.todos.mu.RUnlock()
	return facts
}

func (s *Service) rolePipelineTaskFactsWith(ctx context.Context, t Todo, ask *todoAsk, hidden bool, _ time.Time) rolepipeline.TaskFacts {
	sup := t.Supervision.state(t)
	return rolepipeline.TaskFactsFrom(rolepipeline.TaskFactInput{Done: t.DoneAt != nil && t.StartError == "", Cancelled: t.Cancelled(), StartFailed: t.StartError != "", Waiting: t.WaitingKind != "" && t.WaitingKind != db.WaitingKindOwnerDecision && t.WaitingKind != db.WaitingKindOwnerAction || t.WaitState != nil && t.WaitState.WaitingOn != assistantwire.WaitUser || sup == reviewParked, TakenOver: externalRunActive(t.ExternalRun), Closed: t.closedForGood(), OwnerHeld: ownerHeld(t.Supervision), SupNeedsUser: sup == reviewNeedsUser, SupUserCheck: sup == reviewUserCheck, SupRework: sup == reviewRework, SupParked: sup == reviewParked, Hidden: hidden, HasAsk: ask != nil, AskOutcome: rolepipeline.OutcomeOf(ask, func(a todoAsk) string { return a.Outcome }), Lang: string(s.lang(ctx)), SupervisorSession: supervisorOf(t), TechnicalDetail: t.StartError})
}
