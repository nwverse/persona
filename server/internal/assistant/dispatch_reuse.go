package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// dispatchRecentClose is the window in which a just-closed to-do may still have its Agent linked.
const dispatchRecentClose = 15 * time.Minute

// dispatchOverlap keeps the full tool guidance while allowing a task card or HTTP start response to name the
// existing task in plain language.
type dispatchOverlap struct {
	error
	todoID       string
	todoTitle    string
	taskIndex    int
	certainty    assistantwire.PlanOverlapCertainty
	todoState    assistantwire.PlanOverlapTodoState
	hardIdentity bool
}

func (e dispatchOverlap) Unwrap() error { return e.error }

func (e dispatchOverlap) certaintyOrDefault() assistantwire.PlanOverlapCertainty {
	if e.certainty == assistantwire.PlanOverlapCertaintyConfirmed || e.certainty == assistantwire.PlanOverlapCertaintySuspected {
		return e.certainty
	}
	return assistantwire.PlanOverlapCertaintySuspected
}

// checkDispatchReuse requires a choice for an exact match or a high-confidence overlap before planning. Planning
// keeps the #18725 contract: a distinct_from declaration can separate a writable follow-up from a read-only look
// while the plan is drawn; the read-only scope gate is enforced again at start/dispatch.
func (s *Service) checkDispatchReuse(ctx context.Context, self string, task PlanTask, request *briefs.BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, "", 0, task, request, false)
}

// checkDispatchReuseForStart is the execution-time gate: the read-only scope gate is enforced again when an Agent is
// actually started or a plan Start is resolved.
func (s *Service) checkDispatchReuseForStart(ctx context.Context, self string, task PlanTask, request *briefs.BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, "", 0, task, request, true)
}

func (s *Service) checkDispatchReuseAt(ctx context.Context, self, excludePlanID string, taskIndex int, task PlanTask, request *briefs.BriefRequest, strictReadonly bool) error {
	if task.Skipped || task.ReuseTodo != "" || strings.TrimSpace(task.Continues) != "" || self == "" {
		return nil
	}
	if request == nil && task.InboxItem == "" && task.Title == "" && task.Goal == "" && task.Prompt == "" {
		return nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("cannot check the existing task: %w; nothing was dispatched", err)
	}

	if err := taskapp.ReadonlyClosedFrom(ctx).Recheck(taskIndex, excludePlanID,
		func(machine string) bool { return s.autonomousCaller(ctx, machine, self).Allowed() },
		func(id string) bool {
			todo, ok := s.book().Now(id)
			readonly, err := s.readonlyStage(ctx, id)
			return ok && err == nil && readonly && s.isInternalClosedReadonlyTodo(ctx, todo)
		}); err != nil {
		return err
	}
	var tokens []string
	if request != nil {
		tokens = dispatchmatch.RequestTokens(request.Text)
	}
	eligible := s.book().DispatchCandidates(self, excludePlanID)
	isSelf := func(todo todobook.Todo) bool { return task.TodoID != "" && todo.ID == task.TodoID }

	// Exact title candidates. Only a still-running Agent in the same machine/directory scope is a real duplicate;
	// the read-only scope approval gate below still applies regardless of scope. Different scopes, stopped Agents
	// and recently closed reusable to-dos only contribute receipt hints.
	for _, todo := range eligible {
		if isSelf(todo) || strings.TrimSpace(task.Title) == "" || !dispatchmatch.SameTitle(task.Title, todo.Title) {
			continue
		}
		active := todo.DoneAt == nil && s.todoHasActiveAgent(ctx, todo)
		reusable := !active && (todo.DoneAt == nil || time.Since(*todo.DoneAt) <= dispatchRecentClose) && s.reusableDispatchAgent(ctx, todo)
		if !active && !reusable {
			continue
		}
		running, confirmed := s.runningSameWork(ctx, self, task, todo)
		if err := s.checkMatchedDispatchReuseAt(ctx, self, taskIndex, task, todo, false, dispatchmatch.OverlapCertainty(confirmed), false, running, strictReadonly, excludePlanID != ""); err != nil {
			return err
		}
	}

	// One explicit task/session reference, the same originating message or the same Inbox item identifies the
	// same launch operation. A bare sameRequest match with provably disjoint scope does not block (#53539).
	var isHost func(string, string) bool
	index, certainty, hardIdentity := dispatchmatch.RequestMatch(len(eligible), func(i int) (bool, bool, bool, bool) {
		todo := eligible[i]
		if isSelf(todo) {
			return false, false, false, false
		}
		explicit := dispatchmatch.ExplicitToken(tokens, todo.ID, len(todo.Agents), func(j int) (string, bool) {
			return todo.Agents[j].SessionID, todo.Agents[j].DismissedAt != nil
		})
		sameTitle := dispatchmatch.SameTitle(task.Title, todo.Title)
		sameRequest := false
		if todo.DoneAt == nil && request != nil && request.MessageID != "" && request.Conversation != "" {
			if brief, ok := s.tbriefs.OfTodo(s, todo.ID); ok && brief.Request != nil {
				sameRequest = brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID
			}
		}
		if sameRequest && !sameTitle {
			if isHost == nil {
				isHost = s.hostDirs(ctx)
			}
			sameRequest = !s.sameRequestScopeDisjoint(ctx, task, todo, isHost)
		}
		sameInbox := todo.DoneAt == nil && task.InboxItem != "" && todo.InboxItem == task.InboxItem
		return explicit, sameRequest, sameInbox, sameRequest && sameTitle
	})
	if index >= 0 {
		todo := eligible[index]
		running, confirmed := s.runningSameWork(ctx, self, task, todo)
		if confirmed {
			certainty = assistantwire.PlanOverlapCertaintyConfirmed
		}
		return s.checkMatchedDispatchReuseAt(ctx, self, taskIndex, task, todo, false, certainty, hardIdentity, running, strictReadonly, excludePlanID != "")
	}
	return nil
}

func (s *Service) sameRequestScopeDisjoint(ctx context.Context, task PlanTask, todo todobook.Todo, isHost func(string, string) bool) bool {
	resolve, cachedRepo := dispatchmatch.HomeScopeResolvers(func(machine string) (string, string, string) {
		if m, ok := s.machineByName(ctx, machine); ok {
			return m.ID, m.Home, m.HomeReal
		}
		return "", "", ""
	}, s.cachedTaskRepo)
	sameMachine := func(a, b string) bool { return s.samePlanScopeMachine(ctx, a, b) }
	targetOf := func(t PlanTask) dispatchmatch.ScopeTarget {
		return dispatchmatch.BuildTaskScopeTarget(t.Machine, t.MachinePolicy == machineFlexible, taskRunDir(t), t.Cwd, t.Repo, t.scratchWorkspace(), resolve)
	}
	var planTarget *dispatchmatch.ScopeTarget
	if todo.PlanID != "" {
		if p, idx, err := s.currentPlanAssignment(ctx, todo); err == nil && p != nil && idx >= 0 && idx < len(p.Tasks) {
			t := targetOf(p.Tasks[idx])
			planTarget = &t
		}
	}
	return dispatchmatch.ScopesProvablyDisjoint(targetOf(task),
		dispatchmatch.BuildTodoScopeTargets(len(todo.Agents), func(i int) (string, string, bool) {
			a := todo.Agents[i]
			return a.MachineID, a.Cwd, a.DismissedAt == nil && a.StartError == ""
		}, planTarget, resolve, sameMachine), isHost, sameMachine, cachedRepo)
}

func (s *Service) activeScopeLocations(todo todobook.Todo) []dispatchmatch.Location {
	return dispatchmatch.BuildLocations(len(todo.Agents), func(i int) (string, string, bool) {
		a := todo.Agents[i]
		return a.MachineID, a.Cwd, a.Active() && a.StartError == ""
	})
}

// runningSameWork is the single definition of a blocking duplicate: same title, machine/directory scope and a
// still-running Agent. confirmed=true for a real repository scope; a host/non-repository directory such as a
// home matches as suspected so its plan card is shown but never auto-dismissed.
func (s *Service) runningSameWork(ctx context.Context, self string, task PlanTask, todo todobook.Todo) (running bool, confirmed bool) {
	if strings.TrimSpace(task.Title) == "" || !dispatchmatch.SameTitle(task.Title, todo.Title) {
		return false, false
	}
	if todo.DoneAt != nil || !s.todoHasActiveAgent(ctx, todo) {
		return false, false
	}
	// Scheduled rounds run in fresh conversations, so origin alone is not a reliable identity; the schedule
	// layer (NoteRoundOverlap) verifies the same schedule before recording a skipped run. Title, directory and a
	// live Agent are the blocking facts.
	if s.effectiveScopeMatches(ctx, self, task, todo) {
		return true, true
	}
	dir := taskRunDir(task)
	if m, ok := s.machineByName(ctx, task.Machine); ok {
		dir = proto.ExpandHome(dir, m.Home)
	}
	if dispatchmatch.SameDirectoryMatch(task.Machine, dir, s.activeScopeLocations(todo), func(a, b string) bool { return s.samePlanScopeMachine(ctx, a, b) }) {
		return true, false
	}
	return false, false
}

func distinctReasonMap(task PlanTask) map[string]string {
	return dispatchmatch.ReasonMap(len(task.DistinctFrom), func(i int) (string, string) {
		return task.DistinctFrom[i].TodoID, task.DistinctFrom[i].Reason
	})
}

func (s *Service) isInternalClosedReadonlyTodo(ctx context.Context, todo todobook.Todo) bool {
	brief, ok := s.tbriefs.OfTodo(s, todo.ID)
	st, canRead := s.store().(taskapp.DeliveryDecisionLister)
	if !ok || !canRead || todo.Origin == "" || !todo.ClosedForGood() || todo.Cancelled() || s.todoHasActiveAgent(ctx, todo) {
		return false
	}
	rows, err := st.ListTodoDecisions(ctx, todo.ID, false)
	return err == nil && taskapp.InternalClosedReadonlyEligible(brief.StartedBy, brief.Trigger, brief.Reconstructed, todo.OwnerRequested || brief.Request != nil,
		slices.ContainsFunc(brief.Log, func(e briefs.BriefEvent) bool { return e.Approval != nil || e.DecisionID != "" }), rows)
}

func (s *Service) checkMatchedDispatchReuseAt(ctx context.Context, caller string, taskIndex int, task PlanTask, todo todobook.Todo, similar bool, certainty assistantwire.PlanOverlapCertainty, hardIdentity, runningDuplicate, strictReadonly, fromPlan bool) error {
	reasons := distinctReasonMap(task)
	// At execution/Start time the read-only scope gate is stronger than a bare distinct_from declaration (#29999).
	// A parked historical investigation is the narrow exception: an explicit, non-internal distinct_from reason
	// separates the new work without widening the parked task. Owner Start passes via override or closed distinct_from
	// (#32128); a closed task_plan also passes with owner decision.
	if strictReadonly && s.taskStage(ctx, todo.ID).Readonly && !task.Readonly {
		if s.readonlyOverlapBlocked(ctx, taskIndex, task, todo, reasons, fromPlan, readonlyOverlapPreview(ctx)) {
			if hardIdentity {
				s.observeReadonlyGuard(todo, caller)
			}
			return dispatchOverlap{error: i18n.Err(dispatchmatch.ReadonlyOverlapErrorKey(todo.DoneAt != nil), i18n.Args{"todo": todo.ID}),
				todoID: todo.ID, todoTitle: todo.Title, taskIndex: taskIndex, certainty: assistantwire.PlanOverlapCertaintySuspected,
				todoState: s.todoOverlapState(ctx, todo), hardIdentity: hardIdentity}
		}
		return nil
	}
	// At plan time a writable follow-up to a read-only to-do may be drawn; the read-only approval gate is
	// enforced again at Start (strictReadonly above).
	if !strictReadonly && s.taskStage(ctx, todo.ID).Readonly && !task.Readonly {
		return nil
	}
	if !runningDuplicate {
		// A same Inbox item or originating message, a stopped Agent or a different scope/title is only a hint.
		return nil
	}
	target, canSend := s.overlapAuthorizedAgentSendTarget(ctx, caller, todo)
	match := "matches this request"
	if similar {
		match = "has high overlap with this dispatch"
	}
	err := dispatchmatch.ExistingTodoEntryError(todo.ID, todo.Title, match, target, canSend, todo.DoneAt != nil)
	return dispatchOverlap{error: err, todoID: todo.ID, todoTitle: todo.Title, taskIndex: taskIndex,
		certainty: certainty, todoState: s.todoOverlapState(ctx, todo), hardIdentity: hardIdentity}
}

type readonlyOverlapPreviewKey struct{}

func withReadonlyOverlapPreview(ctx context.Context) context.Context {
	return context.WithValue(ctx, readonlyOverlapPreviewKey{}, true)
}

func readonlyOverlapPreview(ctx context.Context) bool {
	on, _ := ctx.Value(readonlyOverlapPreviewKey{}).(bool)
	return on
}

// readonlyOverlapBlocked reports whether a writable task matched a read-only to-do and none of the narrow
// separation/approval exceptions clears the execution-time gate.
func (s *Service) readonlyOverlapBlocked(ctx context.Context, taskIndex int, task PlanTask, todo todobook.Todo, reasons map[string]string, fromPlan, ownerView bool) bool {
	if !s.taskStage(ctx, todo.ID).Readonly || task.Readonly {
		return false
	}
	parked := todo.Supervision != nil && todo.Supervision.StateOf(todo) == todobook.ReviewParked
	approved := false
	if todo.ClosedForGood() {
		_, approved = s.readonlyWriteApproval(ctx, todo.ID)
	}
	admit := taskapp.ReadonlyClosedFrom(ctx)
	return !dispatchmatch.ReadonlyOverlapCleared(todo.ID, todo.DoneAt != nil, todo.ClosedForGood(), parked, fromPlan, approved, ownerStarts(ctx), ownerView, reasons, ownerOverlapOverrideReason,
		func() bool { return s.isInternalClosedReadonlyTodo(ctx, todo) },
		func() bool {
			return dispatchmatch.ReadonlyClosedAutonomousAllowed(todo.ID, todo.ClosedForGood(), fromPlan, admit != nil, reasons, ownerOverlapOverrideReason) &&
				(admit.WasApproved(taskIndex, todo.ID) || s.admitReadonlyReviews(ctx, admit, taskIndex, todo, reasons))
		})
}

func (s *Service) admitReadonlyReviews(ctx context.Context, admit *taskapp.ReadonlyClosedAdmit, index int, matched todobook.Todo, reasons map[string]string) bool {
	return dispatchmatch.AdmitReadonlyReviews(matched.ID, reasons, ownerOverlapOverrideReason,
		func(id string) (bool, bool, bool, bool, bool) {
			todo, ok := s.book().Now(id)
			readonly, err := s.readonlyStage(ctx, id)
			if !ok || err != nil {
				return false, false, false, false, false
			}
			_, approved := s.readonlyWriteApproval(ctx, id)
			return true, todo.ClosedForGood(), readonly, approved, s.isInternalClosedReadonlyTodo(ctx, todo)
		},
		func(id string) bool { return admit.Match(index, id) })
}

// A reusable original conversation keeps the agent's context; a full compactable context remains reusable.
func (s *Service) reusableDispatchAgent(ctx context.Context, t todobook.Todo) bool {
	for _, a := range t.Agents {
		if a.DismissedAt != nil || a.SessionID == "" || !a.Active() && (t.DoneAt == nil || time.Since(*t.DoneAt) > dispatchRecentClose) {
			continue
		}
		m, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err == nil && dispatchmatch.ReusableSession(m.Reachable, c.Archived, c.IsDeleted(), contextFull(c), compactable(c),
			c.Capabilities == nil || c.Capabilities.StopCause.SupervisorMayResume(),
			c.Status == proto.StatusIdle || c.Status == proto.StatusDone,
			c.State == proto.StateWorking || c.State == proto.StateNeedsYou,
			stoppedAgent(c) && c.Capabilities != nil) {
			return true
		}
	}
	return false
}
