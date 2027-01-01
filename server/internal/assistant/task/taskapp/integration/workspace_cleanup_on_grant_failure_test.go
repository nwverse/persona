package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newGrantScopeEnv(t *testing.T, title string) (*readonlyGrantEnv, string, *assistantwire.TodoExecutionPermission, *db.TodoDecisionRow) {
	t.Helper()
	return newGrantScopeEnvWith(t, title, nil)
}

func newGrantScopeEnvWith(t *testing.T, title string, configure func(*noReportChannelDevices, *readonlyFollowupHub)) (*readonlyGrantEnv, string, *assistantwire.TodoExecutionPermission, *db.TodoDecisionRow) {
	t.Helper()
	e := newReadonlyGrantEnvWith(t, configure)
	e.setRoles(t)
	todoID, sessionID := dispatchReadonlyTask(t, e.svc, e.hub.noReportChannelHub, title, "", map[string]any{"tier": "@review"})
	e.markReadonlyAgentDone(t, sessionID)
	if res := e.svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_review",
		Arguments: json.RawMessage(`{"todo_id":"` + todoID + `","verdict":"needs_user","why_owner":"irreversible","prior_decision":"none","new_context":"found a fix","headline":"Apply?","recommend":"Repair","cost_of_waiting":"Blocked","options":[{"label":"Repair","leads_to":"Apply","grants_execute":true},{"label":"Stop","leads_to":"Close"}]}`)}); res.IsError {
		t.Fatalf("task_review: %+v", res)
	}
	raw := permHTTP(t, e.svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
	var view struct {
		Todo struct {
			Ask *struct {
				AskedAt string `json:"asked_at"`
				Options []struct {
					Label string                                 `json:"label"`
					Offer *assistantwire.TodoExecutionPermission `json:"execution_permission"`
				} `json:"options"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(raw, &view); err != nil || view.Todo.Ask == nil || len(view.Todo.Ask.Options) == 0 || view.Todo.Ask.Options[0].Offer == nil {
		t.Fatalf("todo ask: %v %s", err, raw)
	}
	offer := view.Todo.Ask.Options[0].Offer
	permHTTP(t, e.svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": view.Todo.Ask.AskedAt, "option": "Repair", "execution_mode": offer.Mode, "execution_revision": offer.Revision,
	}, "", http.StatusOK)
	rows, err := e.store.ListTodoDecisions(t.Context(), todoID, false)
	if err != nil || len(rows) != 1 {
		t.Fatalf("grant rows = %+v (%v)", rows, err)
	}
	return e, todoID, offer, &rows[0]
}

func makeLegacyGrant(e *readonlyGrantEnv, t *testing.T, todoID, resetMode string) *db.TodoDecisionRow {
	t.Helper()
	e.mutateDecision(t, todoID, func(row *db.TodoDecisionRow) {
		row.ExecutionRole = "review"
		row.ExecutionWorkspace = "/code/app"
		if resetMode != "" {
			row.ExecutionMode = resetMode
		}
	})
	rows, err := e.store.ListTodoDecisions(t.Context(), todoID, false)
	if err != nil || len(rows) != 1 || rows[0].ExecutionRole != "review" || rows[0].ExecutionWorkspace != "/code/app" {
		t.Fatalf("legacy grant = %+v (%v)", rows, err)
	}
	return &rows[0]
}

func startLegacyNewWorkspaceContinuation(t *testing.T, e *readonlyGrantEnv, todoID, grantID string, hook func()) string {
	t.Helper()
	return startNewWorkspaceContinuationOn(t, e, todoID, grantID, "box", hook)
}

func startNewWorkspaceContinuationOn(t *testing.T, e *readonlyGrantEnv, todoID, grantID, machine string, hook func()) string {
	t.Helper()
	if _, err := runToolJSON(t, e.svc, "conv1", "task_scope", map[string]any{
		"todo_id": todoID, "work_mode": "execute", "decision_id": grantID,
		"change": "Apply the approved fix.", "why": "Owner authorized the repair.",
	}); err != nil {
		t.Fatalf("task_scope execute: %v", err)
	}
	planOut, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Apply approved worktree fix", "prompt": "Apply the approved fix and verify it.", "role": "worker",
		"tier": "dev", "machine": machine, "cwd": "/code/app", "workspace": map[string]any{"new": map[string]string{"branch": "fix/cleanup"}},
		"continues": todoID, "continues_why": "Owner approved writable execution after the review.",
		"done_when": []string{"Fix verified"}, "user_requested": false, "owner_step": "irreversible",
	}}})
	if err != nil {
		t.Fatalf("continuation task_plan: %v (%s)", err, planOut)
	}
	planID := planIDFromOutput(t, planOut)
	endpoint := "/api/v1/task-plans/" + planID
	previewRaw := permHTTP(t, e.svc, http.MethodPost, endpoint+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(previewRaw, &review); err != nil || len(review.Permissions) != 1 || review.Permissions[0].Reason != "" {
		t.Fatalf("continuation preview = %s (%v)", previewRaw, err)
	}
	if hook != nil {
		e.hub.mu.Lock()
		e.hub.onWorktreeCreate = hook
		e.hub.mu.Unlock()
	}
	permHTTP(t, e.svc, http.MethodPost, endpoint+"/permission-start", map[string]any{"permissions": review.Permissions}, "", http.StatusOK)
	return planID
}

func TestCheckExecutionStartFailureReleasesAdmittedCreatedWorktree(t *testing.T) {
	e, todoID, _, _ := newGrantScopeEnv(t, "Audit cleanup failure")
	grant := makeLegacyGrant(e, t, todoID, "")
	e.hub.mu.Lock()
	e.hub.engineCapabilities = true
	e.hub.mu.Unlock()
	startsBefore := e.hub.cleanupStarts()
	startLegacyNewWorkspaceContinuation(t, e, todoID, grant.ID, func() {
		e.mutateDecision(t, todoID, func(row *db.TodoDecisionRow) { row.ExecutionMode = proto.ModePlan })
	})
	waitWorkspaceCond(t, "admitted worktree to be removed on grant failure", func() bool {
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return len(e.hub.removes) == 1
	})
	e.hub.mu.Lock()
	removes := append([]map[string]any(nil), e.hub.removes...)
	e.hub.mu.Unlock()
	if removes[0]["path"] != "/wt/app/fix/cleanup" {
		t.Fatalf("worktree.remove path = %v, want /wt/app/fix/cleanup", removes[0]["path"])
	}
	if got := e.hub.cleanupStarts(); got != startsBefore {
		t.Fatalf("failed continuation started an Agent: starts %d -> %d", startsBefore, got)
	}
}

func TestCheckExecutionStartSuccessKeepsCreatedWorktree(t *testing.T) {
	e, todoID, _, _ := newGrantScopeEnv(t, "Audit cleanup success")
	grant := makeLegacyGrant(e, t, todoID, "")
	e.hub.mu.Lock()
	e.hub.engineCapabilities = true
	e.hub.mu.Unlock()
	startsBefore := e.hub.cleanupStarts()
	startLegacyNewWorkspaceContinuation(t, e, todoID, grant.ID, nil)
	waitWorkspaceCond(t, "continuation to start in its worktree", func() bool {
		if e.store.lastFailure() != "" {
			t.Fatalf("continuation start failed: %s", e.store.lastFailure())
		}
		return e.hub.cleanupStarts() == startsBefore+1
	})
	e.hub.mu.Lock()
	defer e.hub.mu.Unlock()
	if len(e.hub.removes) != 0 {
		t.Fatalf("successful start removed its worktree: %+v", e.hub.removes)
	}
}

func TestCheckExecutionStartUnknownKeepsCreatedWorktree(t *testing.T) {
	e, todoID, _, _ := newGrantScopeEnv(t, "Audit cleanup unknown")
	grant := makeLegacyGrant(e, t, todoID, "")
	e.hub.mu.Lock()
	e.hub.startErr = &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "start outcome unknown", Data: json.RawMessage(`{"delivered":"unknown"}`)}
	e.hub.engineCapabilities = true
	e.hub.mu.Unlock()
	startsBefore := e.hub.cleanupStarts()
	planID := startLegacyNewWorkspaceContinuation(t, e, todoID, grant.ID, nil)
	waitWorkspaceCond(t, "unknown start result to settle", func() bool {
		e.hub.mu.Lock()
		attempted := e.hub.startAttempts > 0
		e.hub.mu.Unlock()
		if !attempted {
			return false
		}
		row, err := e.store.TaskPlan(t.Context(), planID)
		if err != nil || row == nil {
			return false
		}
		var tasks []struct {
			Dispatch struct {
				Failed int `json:"failed"`
			} `json:"dispatch"`
		}
		return json.Unmarshal(row.Tasks, &tasks) == nil && len(tasks) == 1 && tasks[0].Dispatch.Failed > 0
	})
	e.hub.mu.Lock()
	removes := append([]map[string]any(nil), e.hub.removes...)
	e.hub.mu.Unlock()
	if len(removes) != 0 {
		t.Fatalf("unknown start released its worktree: %+v", removes)
	}
	if got := e.hub.cleanupStarts(); got != startsBefore {
		t.Fatalf("unknown start counted a started Agent: starts %d -> %d", startsBefore, got)
	}
}

func TestNonGrantPreStartFailureReleasesCreatedWorktree(t *testing.T) {
	e, todoID, _, _ := newGrantScopeEnv(t, "Audit non-grant cleanup failure")
	grant := makeLegacyGrant(e, t, todoID, "")
	e.hub.mu.Lock()
	e.hub.engineCapabilities = true
	e.hub.mu.Unlock()
	startsBefore := e.hub.cleanupStarts()
	startLegacyNewWorkspaceContinuation(t, e, todoID, grant.ID, func() {
		e.store.failHandoff()
	})
	waitWorkspaceCond(t, "admitted worktree to be removed on handoff failure", func() bool {
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return len(e.hub.removes) == 1
	})
	e.hub.mu.Lock()
	removes := append([]map[string]any(nil), e.hub.removes...)
	e.hub.mu.Unlock()
	if removes[0]["path"] != "/wt/app/fix/cleanup" {
		t.Fatalf("worktree.remove path = %v, want /wt/app/fix/cleanup", removes[0]["path"])
	}
	if got := e.hub.cleanupStarts(); got != startsBefore {
		t.Fatalf("handoff failure started an Agent: starts %d -> %d", startsBefore, got)
	}
}
