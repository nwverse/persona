package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

var readonlyGrantRoles = map[string]assistantwire.ModelTier{
	"review": {Launcher: "claude", DisplayName: "Reviewer", Readonly: true},
	"dev":    {Launcher: "claude", DisplayName: "Developer"},
}

// rebindHub answers the worktree and scratch previews used by pre-resolved isolated workspaces.
type rebindHub struct {
	*noReportChannelHub
	mu                 sync.Mutex
	prepares           []map[string]any
	removes            []map[string]any
	creates            int
	removeErr          error
	releases           int
	onWorktreeCreate   func()
	startErr           error
	startAttempts      int
	engineCapabilities bool
}

func (h *rebindHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	startErr := h.startErr
	h.mu.Unlock()
	if startErr != nil && p.Method == assistantwire.DeviceSessionStart {
		h.mu.Lock()
		h.startAttempts++
		h.mu.Unlock()
		return nil, startErr
	}
	switch p.Method {
	case assistantwire.DeviceWorktreePrepare:
		var in map[string]any
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		h.prepares = append(h.prepares, in)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"root": "/code/app", "repoName": "app", "branch": "main", "path": "/home/example/home/trees/app"})
	case assistantwire.DeviceWorktreeCreate:
		var in struct {
			Cwd    string `json:"cwd"`
			Branch string `json:"branch"`
		}
		_ = json.Unmarshal(p.Params, &in)
		branch := in.Branch
		if branch == "" {
			branch = "task/unknown"
		}
		h.mu.Lock()
		h.creates++
		hook := h.onWorktreeCreate
		h.onWorktreeCreate = nil
		h.mu.Unlock()
		if hook != nil {
			hook()
		}
		return json.Marshal(proto.WorktreeCreateResult{Path: "/wt/app/" + branch, Branch: branch})
	case "worktree.remove":
		var in map[string]any
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		h.removes = append(h.removes, in)
		removeErr := h.removeErr
		h.mu.Unlock()
		if removeErr != nil {
			return nil, removeErr
		}
		return json.Marshal(proto.WorktreeRemoved{Removed: true})
	case taskworkspace.MethodPrefix + "capabilities":
		h.mu.Lock()
		engine := h.engineCapabilities
		h.mu.Unlock()
		if engine {
			return json.Marshal(taskworkspace.Capabilities{})
		}
	case taskworkspace.MethodPrefix + "release":
		h.mu.Lock()
		h.releases++
		h.mu.Unlock()
	case nodeproto.MethodWorkspaceScratchPrepare:
		var req nodeproto.ScratchWorkspaceRequest
		_ = json.Unmarshal(p.Params, &req)
		return json.Marshal(nodeproto.ScratchWorkspaceResult{Path: "/home/example/home/.persona/scratch/" + string(req.TodoID), Created: !req.DryRun})
	case proto.MethodGitStatus:
		var in proto.GitIdentityParams
		if err := json.Unmarshal(p.Params, &in); err != nil || !in.IdentityOnly {
			return nil, errors.New("expected identity probe")
		}
		return json.Marshal(proto.RepositoryIdentity{
			Version: 1, IsRepo: true, PathResolved: true, Cwd: in.Cwd, Root: in.Cwd,
			CommonDir: "/code/app/.git", Origin: "file:/code/upstream.git",
			CommonDirFingerprintSupported: true, CommonDirFingerprint: "physical-id",
		})
	}
	return h.noReportChannelHub.DeviceCall(ctx, p)
}

type readonlyGrantStore struct {
	*readonlyModeStore
	failuresMu sync.Mutex
	failures   []string
	handoffErr error
}

func (s *readonlyGrantStore) GetTodoContextHandoff(ctx context.Context, id string) (*db.TodoContextHandoffRow, error) {
	s.failuresMu.Lock()
	handoffErr := s.handoffErr
	s.failuresMu.Unlock()
	if handoffErr != nil {
		return nil, handoffErr
	}
	return s.readonlyModeStore.GetTodoContextHandoff(ctx, id)
}

func (s *readonlyGrantStore) failHandoff() {
	s.failuresMu.Lock()
	s.handoffErr = errors.New("handoff unavailable")
	s.failuresMu.Unlock()
}

func (s *readonlyGrantStore) FailTodo(_ context.Context, id, reason string, at time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	s.failuresMu.Lock()
	s.failures = append(s.failures, id+": "+reason)
	s.failuresMu.Unlock()
	base := s.readonlyModeStore.legacyFindingsStore.dispositionTestStore.larkGrantStore
	base.mu.Lock()
	defer base.mu.Unlock()
	row, ok := base.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if row.DoneAt == nil {
		done := at.Truncate(time.Microsecond)
		row.DoneAt = &done
	}
	row.StartError, row.UpdatedAt = reason, at
	base.todos[id] = row
	return &row, nil
}

func (s *readonlyGrantStore) RetryTodo(_ context.Context, id string, at time.Time, failureAt ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	base := s.readonlyModeStore.legacyFindingsStore.dispositionTestStore.larkGrantStore
	base.mu.Lock()
	defer base.mu.Unlock()
	row, ok := base.todos[id]
	if !ok {
		return nil, nil, db.ErrTodoNotFound
	}
	if row.StartError == "" || len(failureAt) > 0 && (row.DoneAt == nil || !row.DoneAt.Equal(failureAt[0])) {
		return nil, nil, nil
	}
	done := false
	db.TodoEdit{Done: &done}.Apply(&row, at)
	row.UpdatedAt = at
	base.todos[id] = row
	return &row, &db.TodoRun{}, nil
}

func (s *readonlyGrantStore) lastFailure() string {
	s.failuresMu.Lock()
	defer s.failuresMu.Unlock()
	if len(s.failures) == 0 {
		return ""
	}
	return s.failures[len(s.failures)-1]
}

type readonlyGrantEnv struct {
	svc   *assistant.Service
	hub   *rebindHub
	store *readonlyGrantStore
}

func newReadonlyGrantEnv(t *testing.T) *readonlyGrantEnv {
	t.Helper()
	return newReadonlyGrantEnvWith(t, nil)
}

func newReadonlyGrantEnvWith(t *testing.T, configure func(*noReportChannelDevices, *readonlyFollowupHub)) *readonlyGrantEnv {
	t.Helper()
	base := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{"conv1": {{Role: "user", Kind: proto.KindText, Text: "Proceed"}}},
	}
	base.devices[1].ScratchWorkspace = true
	plain := &noReportChannelHub{readonlyFollowupHub: base, launchers: []proto.Launcher{
		{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"},
	}}
	devs := &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}),
		hub: base}, hub: plain}
	if configure != nil {
		configure(devs, base)
	}
	e := &readonlyGrantEnv{
		hub: &rebindHub{noReportChannelHub: plain},
		store: &readonlyGrantStore{readonlyModeStore: &readonlyModeStore{legacyFindingsStore: &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()},
			custody: map[[2]string]db.CustodyRow{}}},
	}
	if err := e.store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1", "tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	e.svc = newService(assistant.Options{
		Hub:     e.hub,
		Devices: devs,
		Store:   func() assistant.Store { return e.store },
		Logf:    func(string, ...any) {},
	})
	requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]string{"readonly_mode": "sandbox"})
	return e
}

func (e *readonlyGrantEnv) setRoles(t *testing.T) {
	t.Helper()
	for key, value := range map[string]any{
		models.ModelProfilesKey:     models.ModelProfiles{Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: readonlyGrantRoles}}},
		models.ModelProfileStateKey: models.ModelProfileState{Active: "test"},
	} {
		if err := e.store.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]bool{"collaboration_roles": true})
}

// A read-only collaboration role's execution offer pre-resolves a writable role and isolated workspace before the
// owner confirms it. The approved continuation may then start on that writable role and isolated workspace, while
// keeping the same read-only role refused and never narrowing full access.
func TestReadonlyRoleGrantPreResolvesWritableTargetAndStarts(t *testing.T) {
	e := newReadonlyGrantEnv(t)
	e.setRoles(t)
	todoID, sessionID := dispatchReadonlyTask(t, e.svc, e.hub.noReportChannelHub, "Audit role grant", "", map[string]any{"tier": "@review"})
	if todoID == "" || sessionID == "" {
		t.Fatal("readonly role task did not start")
	}
	if res := e.svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_review",
		Arguments: json.RawMessage(`{"todo_id":"` + todoID + `","verdict":"needs_user","why_owner":"irreversible","prior_decision":"none","new_context":"the read-only review found a writable fix","headline":"Apply the fix?","recommend":"Repair","cost_of_waiting":"Blocked","options":[{"label":"Repair","leads_to":"Apply the approved fix","grants_execute":true},{"label":"Stop","leads_to":"Close it"}]}`)}); res.IsError {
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
	if err := json.Unmarshal(raw, &view); err != nil || view.Todo.Ask == nil {
		t.Fatalf("todo ask: %v %s", err, raw)
	}
	idx := slices.IndexFunc(view.Todo.Ask.Options, func(o struct {
		Label string                                 `json:"label"`
		Offer *assistantwire.TodoExecutionPermission `json:"execution_permission"`
	}) bool {
		return o.Label == "Repair"
	})
	if idx < 0 || view.Todo.Ask.Options[idx].Offer == nil {
		t.Fatalf("missing execution offer: %+v", view.Todo.Ask.Options)
	}
	offer := view.Todo.Ask.Options[idx].Offer
	if offer.RoleHandle != "dev" || offer.Workspace == "" || offer.Workspace == "/code/app" || !slices.Contains(offer.AllowedModes, offer.Mode) {
		t.Fatalf("offer did not pre-resolve writable role and isolated workspace: %+v", offer)
	}
	// The owner confirms the pre-resolved offer; the recorded grant carries the writable role and isolated workspace.
	permHTTP(t, e.svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": view.Todo.Ask.AskedAt, "option": "Repair", "execution_mode": offer.Mode, "execution_revision": offer.Revision,
	}, "", http.StatusOK)
	rows, err := e.store.ListTodoDecisions(t.Context(), todoID, false)
	if err != nil || len(rows) != 1 || rows[0].ExecutionRole != "dev" || rows[0].ExecutionWorkspace != offer.Workspace ||
		rows[0].ExecutionMode != offer.Mode || !rows[0].GrantsExecute {
		t.Fatalf("recorded grant = %+v (%v)", rows, err)
	}
	if _, err := runToolJSON(t, e.svc, "conv1", "task_scope", map[string]any{
		"todo_id": todoID, "work_mode": "execute", "decision_id": rows[0].ID,
		"change": "Apply the approved fix.", "why": "Owner authorized the repair.",
	}); err != nil {
		t.Fatalf("task_scope execute: %v", err)
	}

	// Switching to the approved writable role and isolated workspace succeeds on the pre-resolved target.
	startsBefore := e.hub.cleanupStarts()
	planOut, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Apply the approved fix", "prompt": "Apply the approved fix and verify it.", "role": "worker",
		"tier": "dev", "machine": "box", "workspace": "scratch", "continues": todoID,
		"continues_why": "Owner approved writable execution after the review.", "done_when": []string{"Fix verified"},
		"user_requested": false, "owner_step": "irreversible",
	}}})
	if err != nil {
		t.Fatalf("approved continuation task_plan: %v (%s)", err, planOut)
	}
	planID := planIDFromOutput(t, planOut)
	endpoint := "/api/v1/task-plans/" + planID
	previewRaw := permHTTP(t, e.svc, http.MethodPost, endpoint+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(previewRaw, &review); err != nil || len(review.Permissions) != 1 ||
		review.Permissions[0].Effective != offer.Mode || review.Permissions[0].RoleHandle != "dev" ||
		review.Permissions[0].Workspace != offer.Workspace {
		t.Fatalf("continuation preview = %s (%v)", previewRaw, err)
	}
	permHTTP(t, e.svc, http.MethodPost, endpoint+"/permission-start", map[string]any{"permissions": review.Permissions}, "", http.StatusOK)
	waitWorkspaceCond(t, "approved writable continuation to start", func() bool {
		if e.store.lastFailure() != "" {
			row, _ := e.store.TaskPlan(t.Context(), planID)
			planJSON := ""
			if row != nil {
				planJSON = string(row.Tasks)
			}
			t.Fatalf("continuation start failed: %s; offer=%+v; grant=%+v; plan=%s", e.store.lastFailure(), offer, rows[0], planJSON)
		}
		return e.hub.cleanupStarts() == startsBefore+1
	})
	e.hub.wsMu.Lock()
	start := e.hub.backendStarts[len(e.hub.backendStarts)-1]
	e.hub.wsMu.Unlock()
	if start["permission_mode"] != offer.Mode || start["cwd"] != offer.Workspace || start["enforce_readonly"] == true {
		t.Fatalf("continuation start = %+v, offer = %+v", start, offer)
	}
	// The read-only role's original agent is still read-only; the writable continuation did not rewrite its grant.
	if rows, err := e.store.ListTodoDecisions(t.Context(), todoID, false); err != nil || len(rows) != 1 || rows[0].ExecutionRole != "dev" {
		t.Fatalf("grant changed after start: %+v (%v)", rows, err)
	}
}

// A scoped execution grant is bound to the continuation whose scope and target are checked against it. It must not
// clear the closed read-only overlap gate for a separate writable task on another computer or workspace.
func TestClosedReadonlyScopedGrantDoesNotAuthorizeSeparateTask(t *testing.T) {
	for _, tc := range []struct {
		name, machine, cwd string
		workspace          any
	}{
		{name: "other machine and workspace", machine: "server", cwd: "/code/other", workspace: map[string]string{"mode": "existing", "existing": "/code/other"}},
		{name: "other workspace same machine", machine: "box", cwd: "/code/other", workspace: map[string]string{"mode": "existing", "existing": "/code/other"}},
		{name: "same machine isolated workspace", machine: "box", workspace: "scratch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReadonlyGrantEnv(t)
			e.setRoles(t)
			todoID, sessionID := dispatchReadonlyTask(t, e.svc, e.hub.noReportChannelHub, "Audit closed grant", "", map[string]any{"tier": "@review"})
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
			if err != nil || len(rows) != 1 || rows[0].ExecutionWorkspace != offer.Workspace || rows[0].SourceMachine != "box" || rows[0].ExecutionMode != offer.Mode {
				t.Fatalf("scoped grant = %+v (%v)", rows, err)
			}
			requireCleanupHTTP(t, e.svc, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})

			startsBefore := e.hub.cleanupStarts()
			task := map[string]any{
				"title": "Audit closed grant", "goal": "Apply the approved fix", "role": "worker", "tier": "dev",
				"machine": tc.machine, "workspace": tc.workspace, "permission": offer.Mode, "readonly": false,
				"why": tc.machine + " has the repository", "prompt": "Apply the approved fix.", "done_when": []string{"Fix verified"},
				"distinct_from": []map[string]string{{"todo_id": todoID, "reason": "Closed read-only audit; separate writable task"}},
			}
			if tc.cwd != "" {
				task["cwd"] = tc.cwd
			}
			out, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{task}})
			if err == nil {
				t.Fatalf("scoped grant cleared the closed read-only gate for %s: %s", tc.name, out)
			}
			if msg := err.Error(); !strings.Contains(msg, todoID) || !strings.Contains(msg, "distinct_from") {
				t.Fatalf("refusal did not name the closed read-only to-do and guidance: %v", err)
			}
			if got := e.hub.cleanupStarts(); got != startsBefore {
				t.Fatalf("refused task started an Agent: starts %d -> %d", startsBefore, got)
			}
		})
	}
}

func (e *readonlyGrantEnv) mutateDecision(t *testing.T, todoID string, fn func(*db.TodoDecisionRow)) {
	t.Helper()
	st := e.store.readonlyModeStore.legacyFindingsStore.dispositionTestStore.larkGrantStore
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.decisions {
		if st.decisions[i].TodoID == todoID {
			fn(&st.decisions[i])
			return
		}
	}
	t.Fatalf("decision for %s not found", todoID)
}

// A grant recorded before pre-resolution from a read-only collaboration role keeps its old role and checkout. The
// approved continuation may still bind the writable role and admitted isolated workspace at start.
func TestLegacyReadonlyGrantRebindsWritableRoleAndIsolatedWorkspaceAtStart(t *testing.T) {
	e := newReadonlyGrantEnv(t)
	e.setRoles(t)
	todoID, sessionID := dispatchReadonlyTask(t, e.svc, e.hub.noReportChannelHub, "Audit legacy grant", "", map[string]any{"tier": "@review"})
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
	// Simulate a legacy grant recorded from the read-only role and the original checkout.
	e.mutateDecision(t, todoID, func(row *db.TodoDecisionRow) {
		row.ExecutionRole = "review"
		row.ExecutionWorkspace = "/code/app"
	})
	rows, err := e.store.ListTodoDecisions(t.Context(), todoID, false)
	if err != nil || len(rows) != 1 || rows[0].ExecutionRole != "review" || rows[0].ExecutionWorkspace != "/code/app" {
		t.Fatalf("legacy grant = %+v (%v)", rows, err)
	}
	if _, err := runToolJSON(t, e.svc, "conv1", "task_scope", map[string]any{
		"todo_id": todoID, "work_mode": "execute", "decision_id": rows[0].ID,
		"change": "Apply the approved fix.", "why": "Owner authorized the repair.",
	}); err != nil {
		t.Fatalf("task_scope execute: %v", err)
	}
	startsBefore := e.hub.cleanupStarts()
	planOut, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Apply legacy approved fix", "prompt": "Apply the approved fix and verify it.", "role": "worker",
		"tier": "dev", "machine": "box", "workspace": "scratch", "continues": todoID,
		"continues_why": "Owner approved writable execution after the review.", "done_when": []string{"Fix verified"},
		"user_requested": false, "owner_step": "irreversible",
	}}})
	if err != nil {
		t.Fatalf("legacy approved continuation task_plan: %v (%s)", err, planOut)
	}
	planID := planIDFromOutput(t, planOut)
	endpoint := "/api/v1/task-plans/" + planID
	previewRaw := permHTTP(t, e.svc, http.MethodPost, endpoint+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(previewRaw, &review); err != nil || len(review.Permissions) != 1 ||
		review.Permissions[0].Effective != offer.Mode || review.Permissions[0].RoleHandle != "dev" || review.Permissions[0].Reason != "" {
		t.Fatalf("legacy continuation preview = %s (%v)", previewRaw, err)
	}
	permHTTP(t, e.svc, http.MethodPost, endpoint+"/permission-start", map[string]any{"permissions": review.Permissions}, "", http.StatusOK)
	waitWorkspaceCond(t, "legacy approved writable continuation to start", func() bool {
		if e.store.lastFailure() != "" {
			t.Fatalf("legacy continuation start failed: %s", e.store.lastFailure())
		}
		return e.hub.cleanupStarts() == startsBefore+1
	})
	e.hub.wsMu.Lock()
	start := e.hub.backendStarts[len(e.hub.backendStarts)-1]
	e.hub.wsMu.Unlock()
	if start["permission_mode"] != offer.Mode || start["cwd"] == "/code/app" || start["cwd"] != offer.Workspace || start["enforce_readonly"] == true {
		t.Fatalf("legacy continuation start = %+v, offer = %+v", start, offer)
	}
}

// An unscoped owner execute grant still authorizes a separate writable task after the read-only to-do closed.
func TestClosedReadonlyUnscopedGrantStillAuthorizesSeparateTask(t *testing.T) {
	e := newReadonlyGrantEnv(t)
	e.setRoles(t)
	todoID, sessionID := dispatchReadonlyTask(t, e.svc, e.hub.noReportChannelHub, "Audit closed unscoped", "", map[string]any{"tier": "@review"})
	e.markReadonlyAgentDone(t, sessionID)
	requireCleanupHTTP(t, e.svc, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
	now := time.Now().UTC().Add(time.Second)
	if _, err := e.store.InsertTodoDecision(t.Context(), db.TodoDecisionRow{
		ID: "dec_unscoped_owner", TodoID: todoID, Source: db.DecisionCard, Choice: "Execute the implementation",
		GrantsExecute: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("insert unscoped grant: %v", err)
	}
	startsBefore := e.hub.cleanupStarts()
	planOut, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Audit closed unscoped", "goal": "Apply the approved fix", "role": "worker",
		"machine": "box", "workspace": "scratch", "permission": proto.ModeBypass, "readonly": false,
		"why": "box has the repository", "prompt": "Apply the approved fix.", "done_when": []string{"Fix verified"},
		"distinct_from": []map[string]string{{"todo_id": todoID, "reason": "Closed read-only audit; owner approved writable execution"}},
	}}})
	if err != nil {
		t.Fatalf("unscoped owner grant did not authorize separate task: %v (%s)", err, planOut)
	}
	planID := planIDFromOutput(t, planOut)
	if code, body := resumeHTTPJSON(t, e.svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/start", map[string]any{}); code != http.StatusOK && code != http.StatusConflict {
		t.Fatalf("closed successor start = %d %s", code, body)
	}
	waitWorkspaceCond(t, "unscoped closed audit successor start", func() bool {
		if e.store.lastFailure() != "" {
			t.Fatalf("unscoped successor start failed: %s", e.store.lastFailure())
		}
		return e.hub.cleanupStarts() == startsBefore+1
	})
}

func (e *readonlyGrantEnv) markReadonlyAgentDone(t *testing.T, sessionID string) {
	t.Helper()
	h := e.hub.noReportChannelHub.readonlyFollowupHub.cleanupTestHub.workspaceStartHub.resumeFakeHub
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.sessions["box"] {
		if h.sessions["box"][i].SessionID == sessionID {
			h.sessions["box"][i].Status = proto.StatusDone
			h.sessions["box"][i].State = proto.StateIdle
			h.sessions["box"][i].Capabilities = &proto.SessionCapabilities{
				Read: true, Send: true, StopCause: proto.StopTaskCompleted,
			}
			return
		}
	}
	t.Fatalf("read-only session %s not found", sessionID)
}

func planIDFromOutput(t *testing.T, out string) string {
	t.Helper()
	re := regexp.MustCompile(`plan_[0-9a-f]+`)
	id := re.FindString(out)
	if id == "" {
		t.Fatalf("no plan id in receipt: %s", out)
	}
	return id
}
