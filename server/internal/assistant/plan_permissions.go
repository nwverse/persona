package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/planproposal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type planStartInput struct {
	Tasks               []PlanTask              `json:"tasks"`
	Remember            bool                    `json:"remember"`
	SkipIndices         []int                   `json:"skip_indices"`
	AllowOverlapIndices []int                   `json:"allow_overlap_indices"`
	ScheduleGrant       bool                    `json:"schedule_grant"`
	Permissions         []TaskPermissionPreview `json:"permissions"`
	StartReadyOnly      bool                    `json:"start_ready_only"`
}

func (in planStartInput) options() planStartOptions {
	return planStartOptions{skipIndices: in.SkipIndices, allowOverlapIndices: in.AllowOverlapIndices,
		permissions: in.Permissions, startReadyOnly: in.StartReadyOnly}
}

func readPlanStart(w http.ResponseWriter, r *http.Request) (planStartInput, bool) {
	var in planStartInput
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot start tasks"))
		return in, false
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return in, false
		}
	}
	return in, true
}

// The position of every task is stable across reviews, starts and partial resumes.
// Previously admitted and deliberately skipped rows have an empty preview.
type planPermissionReview struct {
	Permissions   []TaskPermissionPreview `json:"permissions"`
	ReadyCount    int                     `json:"ready_count"`
	BlockedCount  int                     `json:"blocked_count"`
	initialStages map[int]assistantwire.RolePipelineStage
}

type planPermissionConflict struct{ review planPermissionReview }

func (e *planPermissionConflict) Error() string {
	return i18n.ErrEnglish("assistant-tasks.review_permissions").Error()
}

func hasDeferredPermissions(p *TaskPlan) bool {
	return p.State == planStarted && slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.PermissionDeferred })
}

func (s *Service) previewPlanPermissions(w http.ResponseWriter, r *http.Request) {
	in, ok := readPlanStart(w, r)
	if !ok {
		return
	}
	ctx := ownerStart(r.Context())
	p, err := s.loadPlan(ctx, r.PathValue("id"))
	if err != nil {
		planErr(w, err)
		return
	}
	if p.State != planOpen && !hasDeferredPermissions(p) {
		planErr(w, errPlanNotOpen)
		return
	}
	if p.directWorkerPlan() {
		s.writePlanStartErr(w, r, planproposal.ErrWorkerRejected)
		return
	}
	review, err := s.reviewPlanPermissions(ctx, p, in.Tasks, in.options())
	if err != nil {
		s.writePlanStartErr(w, r, err)
		return
	}
	apierr.WriteJSON(w, review)
}

func (s *Service) startReviewedPlan(w http.ResponseWriter, r *http.Request) {
	s.handlePlanStart(w, r, true)
}

func (s *Service) startPlanRequest(w http.ResponseWriter, r *http.Request) {
	s.handlePlanStart(w, r, false)
}

func (s *Service) handlePlanStart(w http.ResponseWriter, r *http.Request, reviewed bool) {
	in, ok := readPlanStart(w, r)
	if !ok {
		return
	}
	if (reviewed || in.StartReadyOnly) && len(in.Permissions) == 0 {
		apierr.WriteBody(w, http.StatusConflict, map[string]any{
			"code": "permission_preview_required", "error": i18n.T(s.requestLang(r), "assistant-tasks.review_permissions"),
		})
		return
	}
	ctx := ownerStart(r.Context())
	if in.ScheduleGrant {
		ctx = schedule.ScheduleGranting(ctx)
	}
	p, err := s.startPlanWithOptions(ctx, r.PathValue("id"), in.Tasks, in.Remember, in.options())
	if err != nil {
		var conflict *planPermissionConflict
		if errors.As(err, &conflict) {
			apierr.WriteBody(w, http.StatusConflict, map[string]any{
				"code": "permission_preview_changed", "error": i18n.T(s.requestLang(r), "assistant-tasks.review_permissions"),
				"permissions": conflict.review.Permissions, "ready_count": conflict.review.ReadyCount, "blocked_count": conflict.review.BlockedCount,
			})
			return
		}
		s.writePlanStartErr(w, r, err)
		return
	}
	if !hasDeferredPermissions(p) {
		s.recordSecondOpinionPlanOutcome(ctx, p, assistantwire.SecondOpinionActionApprovedAsIs)
	}
	out := map[string]any{"plan": s.planWithSpace(r.Context(), p)}
	if p.State == planDismissed && p.Resolution == planResolutionCovered {
		out["auto_covered"] = true
		if p.directWorkerPlan() {
			out["message"] = i18n.T(s.requestLang(r), "assistant-tasks.worker_plan_covered")
		}
	}
	if warnings := placementSchedulerWarnings(p.Tasks); len(warnings) > 0 {
		out["warnings"] = warnings
	}
	apierr.WriteJSON(w, out)
}

// Only edits to owner-editable fields are applied, to a freshly loaded plan. A client
// cannot supply a permission source, a confirmation, or the set of rows still pending.
func (s *Service) reviewPlanPermissions(ctx context.Context, p *TaskPlan, edits []PlanTask, opts planStartOptions) (planPermissionReview, error) {
	skip, _, err := planproposal.StartIndices(len(p.Tasks), opts.skipIndices, opts.allowOverlapIndices)
	if err != nil {
		return planPermissionReview{}, planInvalid{err}
	}
	review := planPermissionReview{Permissions: make([]TaskPermissionPreview, len(p.Tasks))}
	if len(edits) > len(p.Tasks) {
		return review, planInvalid{i18n.Err("assistant-tasks.review_permissions")}
	}
	for i := range p.Tasks {
		task := &p.Tasks[i]
		if task.Skipped || (p.State == planStarted && !task.PermissionDeferred) || skip[i] {
			continue
		}
		review.ReadyCount++
		var requested string
		if i < len(edits) {
			before := *task
			if err := applyPlanEdit(task, edits[i]); err != nil {
				return review, planInvalid{err}
			}
			if before.OwnerStep == ownerStepIrreversible && irreversibleScopeChanged(before, *task, edits[i]) {
				return review, planInvalid{i18n.Err("assistant-tasks.irreversible_plan_scope_changed")}
			}
			if task.Permission != before.Permission {
				requested = task.Permission
				// Preserve the original authorization until the new request is
				// validated, including legacy plans with no explicit capability.
				task.Permission, task.CallerPermission = before.Permission, before.CallerPermission
			}
		}
		candidate := *task
		if task.RolePipeline != nil && task.RolePipeline.Enabled {
			pipeline, err := s.previewRolePlan(ctx, candidate)
			if err != nil || pipeline == nil || len(pipeline.Stages) == 0 || pipeline.Stages[0].PersonalAgent != nil || candidate.ReuseTodo != "" {
				// A personal turn or an already linked session is dispatched via
				// a different channel. Never promise new-launch permissions on it.
				review.Permissions[i] = unverifiedPlanPermission(candidate, requested)
				continue
			}
			if review.initialStages == nil {
				review.initialStages = make(map[int]assistantwire.RolePipelineStage)
			}
			review.initialStages[i] = pipeline.Stages[0]
			s.prepareRolePlanStart(ctx, &candidate, pipeline.Stages[0], "")
		}
		fresh := s.reviewTaskPermission(ctx, p, i, candidate, requested)
		if task.RolePipeline != nil {
			fresh.Revision = permissionRevision([]any{fresh.Revision, task.RolePipeline, review.initialStages[i]})
		}
		review.Permissions[i] = fresh
	}
	review.blockDependents(p.Tasks)
	return review, nil
}

func unverifiedPlanPermission(t PlanTask, requested string) TaskPermissionPreview {
	return TaskPermissionPreview{Requested: requested, Reason: "unverified", Machine: t.Machine,
		Launcher: t.Launcher, Workspace: taskRunDir(t), AllowedModes: []string{},
		Revision: permissionRevision([]any{t.Title, t.Prompt, t.Machine, t.Cwd, t.Workspace, t.Launcher, requested, t.RolePipeline})}
}

// Resolve automatic placement and workspace paths without taking a slot or
// creating a worktree. A changed target at confirmation requires a new review.
func (s *Service) reviewTaskPermission(ctx context.Context, p *TaskPlan, i int, t PlanTask, requested string) TaskPermissionPreview {
	if t.Machine == "" && t.Pool == "" && !t.backendWorkspace() && !t.containerWorkspace() {
		if err := s.normalizePlacementConstraints(ctx, &t); err == nil {
			if m, ok, _ := s.recommendPlanMachine(ctx, t, newPlacement("auto", "enforce")); ok {
				t.Machine = m.ID
			}
		}
	}
	if t.Machine != "" && t.Pool == "" && !t.backendWorkspace() && s.placeTask(ctx, &t) {
		if t.ReservedTodoID == "" {
			// Old plans can predate ID reservations. Use the stable plan slot
			// for their preview and execution, including scratch directories.
			t.ReservedTodoID = firstNonEmpty(t.ReuseTodo, t.TodoID, "todo_"+permissionRevision([]any{p.ID, i})[:16])
		}
		if err := s.normalizeDispatchWorkspace(ctx, "", p.Conversation, &t); err != nil || s.resolveTaskWorkspaceForDispatch(ctx, &t, false) != nil {
			return unverifiedPlanPermission(t, requested)
		}
	}
	fresh := s.previewTaskPermission(ctx, t, requested)
	if fresh.Reason == "" {
		p.Tasks[i].ReservedTodoID = t.ReservedTodoID
	}
	return fresh
}

// A deferred prerequisite must not be removed like a duplicate. Propagate the
// deferral through both parent and predecessor links, including reverse order.
func (review *planPermissionReview) blockDependents(tasks []PlanTask) {
	dependents := make(map[string][]int)
	var blocked []int
	for i, task := range tasks {
		preview := review.Permissions[i]
		if preview.Reason != "" {
			blocked = append(blocked, i)
		} else if preview.Revision != "" {
			for _, id := range task.After {
				dependents[strings.TrimSpace(id)] = append(dependents[strings.TrimSpace(id)], i)
			}
			if parent := strings.TrimSpace(task.PartOf); parent != "" {
				dependents[parent] = append(dependents[parent], i)
			}
		}
	}
	for len(blocked) > 0 {
		task := tasks[blocked[0]]
		blocked = blocked[1:]
		review.BlockedCount++
		review.ReadyCount--
		for _, id := range []string{task.ReservedTodoID, task.ReuseTodo} {
			if id == "" {
				continue
			}
			for _, i := range dependents[id] {
				if review.Permissions[i].Reason != "" {
					continue
				}
				review.Permissions[i].Reason = "blocked_dependency"
				blocked = append(blocked, i)
			}
		}
	}
}

// Recompute just before admission, under the same plan lock as a normal owner
// start. A stale "start ready" tap must never start newly compatible tasks.
func (s *Service) confirmPlanPermissions(ctx context.Context, p *TaskPlan, edits []PlanTask, opts *planStartOptions) error {
	review, err := s.reviewPlanPermissions(ctx, p, edits, *opts)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(opts.permissions, review.Permissions) ||
		review.BlockedCount > 0 && (!opts.startReadyOnly || review.ReadyCount == 0) {
		return &planPermissionConflict{review}
	}
	opts.excluded = make(map[int]bool)
	for i, fresh := range review.Permissions {
		task := &p.Tasks[i]
		if p.State == planStarted && !task.PermissionDeferred {
			opts.excluded[i] = true
			continue
		}
		task.PermissionDeferred = fresh.Reason != ""
		if task.PermissionDeferred {
			opts.excluded[i] = true
			continue
		}
		if !task.Skipped && !slices.Contains(opts.skipIndices, i) {
			if stage, ok := review.initialStages[i]; ok {
				// Stage zero can be narrower than the job. Preserve the original
				// ceiling when constructing the remaining stages.
				if opts.pipelineReadonly == nil {
					opts.pipelineReadonly = make(map[int]bool)
				}
				opts.pipelineReadonly[i] = dispatchcap.ReadonlyIntent(task.Readonly, task.Permission, task.Capability)
				s.prepareRolePlanStart(ctx, task, stage, "")
			}
			applyTaskPermissionConfirmation(task, fresh)
		}
	}
	return nil
}

// During a partial resume, earlier tasks may finish while new to-dos are being
// created. Merge the new bindings into the latest version without replacing
// any sibling's start outcome, queue state, or permission confirmation.
func (s *Service) saveAdmittedTasks(ctx context.Context, p *TaskPlan, opts planStartOptions) (bool, error) {
	if len(opts.excluded) == 0 {
		return s.movePlan(ctx, p, planStarted)
	}
	s.tasks.planEdits.acquire(p.ID)
	defer s.tasks.planEdits.release(p.ID)
	for attempt := 0; attempt < 3; attempt++ {
		current, err := s.loadPlan(ctx, p.ID)
		if err != nil {
			return false, err
		}
		if current.State != planStarted || len(current.Tasks) != len(p.Tasks) {
			return false, errPlanNotOpen
		}
		for i := range opts.excluded {
			p.Tasks[i] = current.Tasks[i]
		}
		saved, err := s.movePlanVersion(ctx, p, planStarted, &current.UpdatedAt)
		if err != nil || saved {
			return saved, err
		}
	}
	return false, errPlanNotOpen
}

// A failed dispatch remains failed if the confirmed launch is no longer
// available. Do this before reopening the to-do or sending any input.
func (s *Service) checkRetryPermissions(ctx context.Context, t PlanTask) error {
	p := t.PermissionConfirmation
	if p == nil {
		return nil
	}
	fresh := s.previewTaskPermission(ctx, t, p.Effective)
	if fresh.Reason != "" || !p.sameTarget(fresh) {
		return errExecutionPermissionChanged
	}
	return nil
}
