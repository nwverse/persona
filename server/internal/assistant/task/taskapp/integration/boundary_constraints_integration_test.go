package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskPlanBoundaryConstraintsFlowAndHubGate(t *testing.T) {
	h := &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")}
	h.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	s := newService(assistant.Options{Hub: h, Devices: devices.New(devices.Options{}), Logf: func(string, ...any) {}})
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]string{"machine_id": "server", "main": "conv1"})

	// 1. Contradictory boundary_constraints fails closed before creating any plan.
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Bad boundary task", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repo", "user_requested": true,
		"prompt": "Check files.", "done_when": []string{"Checked"},
		"boundary_constraints": map[string]any{
			"no_file_writes": true,
			"writable_roots": []string{"/code/app"},
		},
	}}}); err == nil || !strings.Contains(err.Error(), "no_file_writes") {
		t.Fatalf("expected contradictory boundary_constraints refusal, got %v", err)
	}

	// 2. Valid task_plan with both free-text out_of_bounds (advisory) and structured boundary_constraints.
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Scoped audit task", "readonly": false, "owner_step": "irreversible", "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"why": "box has the repo", "user_requested": false,
		"prompt":        "Audit only docs and report findings.",
		"goal":          "Audit docs safely",
		"done_when":     []string{"Audit summary reported"},
		"out_of_bounds": []string{"Do not modify unrelated packages"},
		"boundary_constraints": map[string]any{
			"no_git_push_merge": true,
			"no_outward_send":   true,
			"writable_roots":    []string{"/code/app/docs"},
			"denied_tools":      []string{"task_spawn"},
		},
	}}})
	if err != nil {
		t.Fatalf("task_plan with boundary_constraints failed: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("missing plan id in output: %s", out)
	}
	planPath := taskPlansPath + planID

	// Verify brief carries both advisory out_of_bounds and enforceable boundary_constraints.
	var card struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, planPath, nil), &card); err != nil {
		t.Fatal(err)
	}
	task := card.Plan.Tasks[0]
	if task.Brief == nil || len(task.Brief.OutOfBounds) != 1 || !task.Brief.BoundaryConstraints.Active() {
		t.Fatalf("expected brief with out_of_bounds and boundary_constraints, got %+v", task.Brief)
	}
	if !task.Brief.BoundaryConstraints.NoGitPushMerge || !task.Brief.BoundaryConstraints.NoOutwardSend {
		t.Fatalf("unexpected brief boundary_constraints: %+v", task.Brief.BoundaryConstraints)
	}

	// 3. Irreversible plan Start rejects edits that attempt to alter boundary_constraints.
	editCode, editBody := resumeHTTPJSON(t, s, http.MethodPost, planPath+"/start", map[string]any{
		"tasks": []map[string]any{{
			"boundary_constraints": map[string]any{"no_git_push_merge": false, "no_outward_send": false},
		}},
	})
	if editCode == http.StatusOK {
		t.Fatalf("expected Start edit relaxing boundary_constraints on irreversible plan to fail, got 200 %s", editBody)
	}

	// 4. Approve Start and verify session.start receives boundary_constraints wire parameter.
	requireCleanupHTTP(t, s, http.MethodPost, planPath+"/start", nil)
	waitWorkspaceCond(t, "constrained task to start", func() bool { return h.cleanupStarts() == 1 })
	h.wsMu.Lock()
	startParams := h.backendStarts[0]
	h.wsMu.Unlock()
	rawBC, err := json.Marshal(startParams[proto.ParamBoundaryConstraints])
	if err != nil {
		t.Fatal(err)
	}
	var sentBC proto.BoundaryConstraints
	if err := json.Unmarshal(rawBC, &sentBC); err != nil || !sentBC.NoGitPushMerge || !sentBC.NoOutwardSend {
		t.Fatalf("session.start params missing expected boundary_constraints: %s (%v)", rawBC, err)
	}

	// Locate started worker session id to verify hub MCP gate enforcement.
	var startedCard struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, planPath, nil), &startedCard); err != nil {
		t.Fatal(err)
	}
	todoID := startedCard.Plan.Tasks[0].TodoID
	if todoID == "" {
		t.Fatal("started task missing todo_id")
	}
	waitWorkspaceCond(t, "todo linked agent", func() bool { return len(readTodoAPI(t, s, todoID).Agents) > 0 })
	ag := readTodoAPI(t, s, todoID).Agents[0]
	workerMachine, workerSession := ag.MachineID, ag.SessionID

	callWorkerMCP := func(tool string, args map[string]any) proto.ToolResult {
		t.Helper()
		rawArgs, _ := json.Marshal(args)
		return callAgentTool(t, s, workerMachine, workerSession, tool, rawArgs)
	}

	toolText := func(tr proto.ToolResult) string {
		if len(tr.Content) == 0 {
			return ""
		}
		return tr.Content[0].Text
	}

	// Hub gate blocks outward send (a2a_send, phone_notify) and denied_tools (task_spawn).
	for _, blockedTool := range []string{"a2a_send", "phone_notify", "task_spawn"} {
		tr := callWorkerMCP(blockedTool, map[string]any{})
		if !tr.IsError || !strings.Contains(toolText(tr), "boundary_constraints") {
			t.Fatalf("hub gate should deny %s, got isError=%v text=%q", blockedTool, tr.IsError, toolText(tr))
		}
	}

	// Hub gate allows internal supervision reporting (todo_decisions).
	trAllow := callWorkerMCP("todo_decisions", map[string]any{})
	if trAllow.IsError && strings.Contains(toolText(trAllow), "boundary_constraints") {
		t.Fatalf("hub gate unexpectedly blocked todo_decisions: %q", toolText(trAllow))
	}

	// 5. Legacy plain-text out_of_bounds without boundary_constraints remains 100% compatible.
	legacyOut, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Legacy bounds task", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"why": "box has the repo", "user_requested": true,
		"prompt":        "Update README.",
		"done_when":     []string{"README updated"},
		"out_of_bounds": []string{"Leave other files untouched"},
	}}})
	if err != nil {
		t.Fatalf("legacy out_of_bounds task_plan failed: %v (%s)", err, legacyOut)
	}
	waitWorkspaceCond(t, "legacy task to start", func() bool { return h.cleanupStarts() == 2 })
	h.wsMu.Lock()
	legacyStart := h.backendStarts[1]
	h.wsMu.Unlock()
	if _, hasBC := legacyStart[proto.ParamBoundaryConstraints]; hasBC {
		t.Fatalf("legacy task without boundary_constraints should omit %s from start params: %+v", proto.ParamBoundaryConstraints, legacyStart)
	}
}
