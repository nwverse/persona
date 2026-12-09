package assistant

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchsep"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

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

// checkDispatchReuse requires a choice for an exact match or a high-confidence overlap before dispatch.
func (s *Service) checkDispatchReuse(ctx context.Context, self string, task PlanTask, request *BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, "", 0, task, request)
}

func (s *Service) checkDispatchReuseAt(ctx context.Context, self, excludePlanID string, taskIndex int, task PlanTask, request *BriefRequest) error {
	if task.Skipped || task.ReuseTodo != "" || strings.TrimSpace(task.Continues) != "" || self == "" {
		return nil
	}
	if request == nil && task.InboxItem == "" && task.Title == "" && task.Goal == "" && task.Prompt == "" {
		return nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("cannot check the existing task: %w; nothing was dispatched", err)
	}

	var tokens []string
	if request != nil {
		tokens = strings.FieldsFunc(request.Text, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		})
	}
	s.todos.mu.RLock()
	var eligible []Todo
	for _, todo := range s.todos.todos {
		if todo.Cancelled() || todo.failedStart() || (excludePlanID != "" && todo.PlanID == excludePlanID) {
			continue
		}
		if todo.Origin == self || todo.Supervision != nil && todo.Supervision.Supervisor == self {
			eligible = append(eligible, copyTodoLocked(todo))
		}
	}
	s.todos.mu.RUnlock()

	// Repeating the exact title of current work is deterministic evidence.
	// A separation declaration alone does not establish overlapping scope.
	remaining := eligible[:0]
	distinct := distinctReasonMap(task)
	var firstOverlap error
	var missing []string
	for _, todo := range eligible {
		titleMatch := strings.TrimSpace(task.Title) != "" && sameNormalizedTitle(task.Title, todo.Title)
		activeSameTitle := titleMatch && todo.DoneAt == nil && s.todoHasActiveAgent(ctx, todo)
		reusableSameTitle := titleMatch && (todo.DoneAt == nil || time.Since(*todo.DoneAt) <= dispatchRecentClose) && s.reusableDispatchAgent(ctx, todo)
		sameTitle := activeSameTitle || reusableSameTitle
		if !sameTitle {
			remaining = append(remaining, todo)
			continue
		}
		certainty := assistantwire.PlanOverlapCertaintySuspected
		if sameTitle && todo.DoneAt == nil && sameOriginOrDirection(self, task, todo) && s.effectiveScopeMatches(ctx, self, task, todo) {
			certainty = assistantwire.PlanOverlapCertaintyConfirmed
		}
		if err := s.checkMatchedDispatchReuseAt(ctx, self, taskIndex, task, todo, false, certainty, false); err != nil {
			if firstOverlap == nil {
				firstOverlap = err
			}
			if !dispatchsep.Covered(todo.ID, distinct) {
				missing = append(missing, todo.ID)
			}
		}
	}
	if firstOverlap != nil {
		if len(missing) > 1 {
			return fmt.Errorf("%w %s", firstOverlap, dispatchsep.NeedsReason(missing))
		}
		return firstOverlap
	}
	// An accepted separation clears only that task, never other request, Inbox
	// or semantic matches. Exclude it so it cannot mask another candidate.
	eligible = remaining

	var exact, bound []Todo
	boundCertainty := map[wireids.TodoID]assistantwire.PlanOverlapCertainty{}
	boundHard := map[wireids.TodoID]bool{}
	for _, todo := range eligible {
		explicit := false
		for _, token := range tokens {
			if token == todo.ID {
				explicit = true
				break
			}
			for _, agent := range todo.Agents {
				if agent.DismissedAt == nil && agent.SessionID != "" &&
					(token == agent.SessionID || sessionIDPrefix(token, agent.SessionID)) {
					explicit = true
					break
				}
			}
		}
		if explicit {
			exact = append(exact, todo)
		}
		if todo.DoneAt != nil {
			continue
		}
		sameRequest := false
		if request != nil && request.MessageID != "" && request.Conversation != "" {
			if brief, ok := s.briefOfTodo(todo.ID); ok && brief.Request != nil {
				sameRequest = brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID
			}
		}
		sameInbox := task.InboxItem != "" && todo.InboxItem == task.InboxItem
		if sameRequest || sameInbox {
			bound = append(bound, todo)
			id := wireids.TodoID(todo.ID)
			if sameInbox {
				boundCertainty[id] = assistantwire.PlanOverlapCertaintyConfirmed
				boundHard[id] = true
			} else if sameRequest && sameNormalizedTitle(task.Title, todo.Title) {
				if boundCertainty[id] == "" {
					boundCertainty[id] = assistantwire.PlanOverlapCertaintyConfirmed
				}
			} else if boundCertainty[id] == "" {
				boundCertainty[id] = assistantwire.PlanOverlapCertaintySuspected
			}
		}
	}
	if len(exact) == 0 {
		exact = bound
	}
	var todo Todo
	similar := false
	certainty := assistantwire.PlanOverlapCertaintySuspected
	hardIdentity := false
	if len(exact) == 1 {
		todo = exact[0]
		id := wireids.TodoID(todo.ID)
		if c, ok := boundCertainty[id]; ok {
			certainty = c
		}
		hardIdentity = boundHard[id]
	} else {
		// Several IDs can be mentioned for context. Still check whether the proposed work overlaps a task.
		var found bool
		todo, found = s.similarDispatch(ctx, task, request, eligible)
		if !found {
			return nil
		}
		similar = true
	}
	return s.checkMatchedDispatchReuseAt(ctx, self, taskIndex, task, todo, similar, certainty, hardIdentity)
}

func distinctReasonMap(task PlanTask) map[string]string {
	reasons := make(map[string]string, len(task.DistinctFrom))
	for _, d := range task.DistinctFrom {
		reasons[strings.TrimSpace(d.TodoID)] = strings.TrimSpace(d.Reason)
	}
	return reasons
}

func (s *Service) checkMatchedDispatchReuseAt(ctx context.Context, caller string, taskIndex int, task PlanTask, todo Todo, similar bool, certainty assistantwire.PlanOverlapCertainty, hardIdentity bool) error {
	reasons := distinctReasonMap(task)
	if dispatchsep.Covered(todo.ID, reasons) {
		// Only an owner Start may use the internal override wording. Another caller cannot mint it by quoting it.
		if reasons[todo.ID] != ownerOverlapOverrideReason || ownerStarts(ctx) ||
			!s.todoHasActiveAgent(ctx, todo) && !s.reusableDispatchAgent(ctx, todo) {
			return nil
		}
	}
	target, canSend := s.overlapAuthorizedAgentSendTarget(ctx, caller, todo)
	if s.todoStages(ctx)[todo.ID].Readonly && !task.Readonly { // read-only follow-ups still go to the original Agent
		return dispatchOverlap{error: i18n.Err("assistant-tasks.readonly_overlap", i18n.Args{"todo": todo.ID}),
			todoID: todo.ID, todoTitle: todo.Title, taskIndex: taskIndex, certainty: certainty,
			todoState: s.todoOverlapState(ctx, todo), hardIdentity: hardIdentity}
	}
	match := "matches this request"
	if similar {
		match = "has high overlap with this dispatch"
	}
	var err error
	if canSend {
		err = fmt.Errorf("existing to-do %s (%q) %s. Use agent_send to %s if available, "+
			"use task_plan with continues and continues_why to replace it on the original to-do, "+
			"or give distinct_from for every matching todo_id with a nonempty reason why this is separate work "+
			"(for example a different functional scope or independent validation); the reasons are kept on the new task. "+
			"For follow-up requirements use task_scope with the full expanded done_when, then agent_send "+
			"(resume=true and resume_why if stopped) to the original session. Nothing was dispatched", todo.ID, todo.Title, match, target)
	} else {
		err = fmt.Errorf("existing to-do %s (%q) %s. "+
			"Use task_plan with continues and continues_why to replace it on the original to-do, "+
			"or give distinct_from for every matching todo_id with a nonempty reason why this is separate work; "+
			"the reasons are kept on the new task. Nothing was dispatched", todo.ID, todo.Title, match)
	}
	if missing := dispatchsep.Missing([]string{todo.ID}, reasons); len(missing) > 0 {
		err = fmt.Errorf("%s %w", dispatchsep.NeedsReason(missing), err)
	}
	return dispatchOverlap{
		error:        err,
		todoID:       todo.ID,
		todoTitle:    todo.Title,
		taskIndex:    taskIndex,
		certainty:    certainty,
		todoState:    s.todoOverlapState(ctx, todo),
		hardIdentity: hardIdentity,
	}
}

// An available original conversation requires a concrete reason for separation.
// A full context that the runtime can compact remains reusable.
func (s *Service) reusableDispatchAgent(ctx context.Context, t Todo) bool {
	for _, a := range t.Agents {
		if a.DismissedAt != nil || a.SessionID == "" || !a.active() && (t.DoneAt == nil || time.Since(*t.DoneAt) > dispatchRecentClose) {
			continue
		}
		m, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil || !m.Reachable || c.Archived || c.IsDeleted() || contextFull(c) && !compactable(c) {
			continue
		}
		if c.Capabilities != nil && !c.Capabilities.StopCause.SupervisorMayResume() {
			continue
		}
		if (c.Status == proto.StatusIdle || c.Status == proto.StatusDone) && c.State != proto.StateWorking && c.State != proto.StateNeedsYou || stoppedAgent(c) && c.Capabilities != nil {
			return true
		}
	}
	return false
}

func sessionIDPrefix(token, session string) bool {
	if len(token) != 8 || !strings.HasPrefix(session, token) {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}
