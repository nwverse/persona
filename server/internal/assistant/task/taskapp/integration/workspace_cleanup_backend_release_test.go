package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type backendCleanupHub struct {
	*workspaceStartHub
	releaseCalls atomic.Int32
	acquires     atomic.Int32
	startCalls   atomic.Int32
	mu           sync.Mutex
	releasedUses []string
	startErr     error
}

func (h *backendCleanupHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case taskworkspace.MethodPrefix + "release":
		var req taskworkspace.Request
		_ = json.Unmarshal(p.Params, &req)
		h.mu.Lock()
		h.releasedUses = append(h.releasedUses, req.UseID)
		h.mu.Unlock()
		h.releaseCalls.Add(1)
	case taskworkspace.MethodPrefix + "acquire":
		h.acquires.Add(1)
	case assistant.DeviceSessionStart, devicewire.MethodStartBackendSession:
		h.startCalls.Add(1)
		h.mu.Lock()
		err := h.startErr
		h.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return h.workspaceStartHub.DeviceCall(ctx, p)
}

type backendCleanupEnv struct {
	t            *testing.T
	ctx          context.Context
	database     *db.DB
	store        *repositorystore.Store
	hub          *backendCleanupHub
	s            *assistant.Service
	todoID       string
	planID       string
	opID         string
	worktreePath string
}

func newBackendCleanupEnv(t *testing.T, executionDecision string) *backendCleanupEnv {
	t.Helper()
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const todoID, planID, opID, homeDir, repoRoot = "todo_cleanup_backend", "plan_cleanup_backend", "op_cleanup_backend", "/home/example", "/code/app"
	snapshot, err := repositorywire.LocalSnapshot("assistant", todoID, repositorywire.PreparationRepository{
		RepoID:         "local",
		DirectoryAlias: "app",
		RequestedRef:   repositorywire.RequestedRef{Kind: "branch", Value: "main"},
		Local:          &repositorywire.LocalCheckout{CommonDir: repoRoot + "/.git", Commit: strings.Repeat("a", 40)},
	})
	if err != nil {
		t.Fatalf("repository snapshot: %v", err)
	}
	source := workspacenaming.Source{
		Manager:      "assistant",
		TodoID:       todoID,
		MachineID:    "box",
		Title:        "Backend cleanup task",
		PlannedAt:    time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC),
		Timezone:     "UTC",
		Rules:        workspacenaming.Defaults(),
		Layout:       repositorywire.LayoutRoot,
		TaskBranch:   "fix/cleanup-backend",
		Repositories: snapshot,
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: homeDir})
	if preview.Plan == nil {
		t.Fatalf("resolve naming plan: %+v", preview)
	}
	plan := *preview.Plan
	now := time.Now().UTC()
	failedAt := now.Add(-30 * time.Second)
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Backend cleanup task", Origin: "conv1", ItemType: db.ItemTypeTask,
		PlanID: planID, CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveWorkspaceNamingPlan(ctx, todoID, opID, 0, plan); err != nil {
		t.Fatal(err)
	}
	began, err := store.BeginTaskWorkspace(ctx, todoID, opID, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	ready := taskworkspace.Record{
		SchemaVersion: 1, WorkspaceID: began.WorkspaceID, OperationID: opID, NodeOperationID: opID,
		Plan: plan, InputDigest: taskworkspace.InputKey(plan), State: "ready", Uses: []string{},
		Repositories: []taskworkspace.Instance{{
			RepoID: "local", Input: plan.Source.Repositories.Repositories[0], Origin: repositorywire.WorkspaceOriginManaged,
			RelativePath: ".", Path: plan.RootPath, CommonDir: repoRoot + "/.git",
			TaskBranch: "fix/cleanup-backend", ResolvedRef: "refs/heads/main", ResolvedCommit: strings.Repeat("a", 40), State: "ready",
		}},
	}
	if _, err := store.SaveTaskWorkspaceResult(ctx, todoID, opID, began.Revision, ready); err != nil {
		t.Fatal(err)
	}
	if _, err := database.FailTodo(ctx, todoID, "launch retry trigger", failedAt); err != nil {
		t.Fatal(err)
	}
	task := map[string]any{
		"title":     "Backend cleanup task",
		"goal":      "Apply approved changes on the managed workspace",
		"role":      "worker",
		"machine":   "box",
		"cwd":       plan.RootPath,
		"prompt":    "Apply approved changes",
		"done_when": []string{"Tests pass"},
		"todo_id":   todoID,
		"workspace": map[string]any{"new": map[string]any{"branch": "fix/cleanup-backend"}},
		"workspace_resolved": map[string]any{
			"machine":      "box",
			"path":         plan.RootPath,
			"branch":       "fix/cleanup-backend",
			"operation_id": opID,
		},
		"error": "launch retry trigger",
	}
	if executionDecision != "" {
		task["continues"] = todoID
		task["continues_why"] = "Owner approved the continuation."
		task["execution_decision_id"] = executionDecision
		task["permission"] = "bypassPermissions"
	}
	tasks, err := json.Marshal([]map[string]any{task})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: planID, Conversation: "conv1", State: "started", Tasks: tasks, CreatedAt: failedAt, UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}
	hub := &backendCleanupHub{workspaceStartHub: newWorkspaceStartHub(homeDir, repoRoot)}
	physical := ready
	hub.physical[opID] = &physical
	svc := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	return &backendCleanupEnv{t: t, ctx: ctx, database: database, store: store, hub: hub, s: svc,
		todoID: todoID, planID: planID, opID: opID, worktreePath: plan.RootPath}
}

func (e *backendCleanupEnv) retry() {
	e.t.Helper()
	code, body := resumeHTTPJSON(e.t, e.s, http.MethodPost, "/api/v1/todos/"+e.todoID+"/retry", map[string]any{})
	if code != http.StatusOK {
		e.t.Fatalf("POST retry = %d: %s", code, body)
	}
}

func (e *backendCleanupEnv) uses() []string {
	e.t.Helper()
	rec, err := e.store.TaskWorkspace(e.ctx, e.todoID, e.opID)
	if err != nil || rec == nil {
		e.t.Fatalf("TaskWorkspace = %+v (%v)", rec, err)
	}
	return rec.Uses
}

func TestCheckExecutionStartFailureReleasesAdmittedBackendWorkspace(t *testing.T) {
	e := newBackendCleanupEnv(t, "dec_missing_grant")
	e.retry()
	waitWorkspaceCond(t, "backend workspace launch use to be released on grant failure", func() bool {
		return e.hub.releaseCalls.Load() == 1 && len(e.uses()) == 0
	})
	if got := e.hub.startCalls.Load(); got != 0 {
		t.Fatalf("failed continuation started an Agent: start calls = %d", got)
	}
	e.hub.mu.Lock()
	released := append([]string(nil), e.hub.releasedUses...)
	e.hub.mu.Unlock()
	if len(released) != 1 || !strings.HasPrefix(released[0], "launch_") {
		t.Fatalf("released uses = %v, want one launch use", released)
	}
}

func TestCheckExecutionStartSuccessKeepsAdmittedBackendWorkspace(t *testing.T) {
	e := newBackendCleanupEnv(t, "")
	e.retry()
	waitWorkspaceCond(t, "backend workspace continuation to start", func() bool {
		return e.hub.startCalls.Load() == 1 && len(e.uses()) == 1
	})
	if got := e.hub.releaseCalls.Load(); got != 0 {
		t.Fatalf("successful start released its backend workspace: release calls = %d", got)
	}
}

func TestCheckExecutionStartUnknownKeepsAdmittedBackendWorkspace(t *testing.T) {
	e := newBackendCleanupEnv(t, "")
	e.hub.mu.Lock()
	e.hub.startErr = &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "start outcome unknown", Data: json.RawMessage(`{"delivered":"unknown"}`)}
	e.hub.mu.Unlock()
	e.retry()
	waitWorkspaceCond(t, "unknown backend start to settle", func() bool {
		row, err := e.database.GetTodo(e.ctx, e.todoID)
		return e.hub.startCalls.Load() > 0 && err == nil && row.StartError != "launch retry trigger"
	})
	if got := e.hub.releaseCalls.Load(); got != 0 {
		t.Fatalf("unknown start released its backend workspace: release calls = %d", got)
	}
	if uses := e.uses(); len(uses) != 1 || !strings.HasPrefix(uses[0], "launch_") {
		t.Fatalf("unknown start workspace uses = %v, want one kept launch use", uses)
	}
}
