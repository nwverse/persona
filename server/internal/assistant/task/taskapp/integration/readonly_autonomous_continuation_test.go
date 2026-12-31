package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type autonomousContStore struct {
	*dispositionTestStore
	auditWrites atomic.Int32
}

func (st *autonomousContStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == autonomy.AuditStorageKey {
		st.auditWrites.Add(1)
	}
	return st.dispositionTestStore.PutSetting(ctx, key, v)
}

func (st *autonomousContStore) ReleaseTodoAgent(_ context.Context, todoID, machineID, sessionID string, at time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.agents {
		if st.agents[i].TodoID == todoID && st.agents[i].MachineID == machineID && st.agents[i].SessionID == sessionID && st.agents[i].ReleasedAt == nil {
			t := at
			st.agents[i].ReleasedAt = &t
		}
	}
	return nil
}

type autonomousReadonlyContFixture struct {
	t      *testing.T
	s      *assistant.Service
	h      *readonlyFollowupHub
	st     *autonomousContStore
	leadID string
	todoID string
	roSess string
	starts int
}

func newAutonomousReadonlyContFixture(t *testing.T, policy, permTier string, turn proto.Item) *autonomousReadonlyContFixture {
	t.Helper()
	st := &autonomousContStore{dispositionTestStore: newDispositionTestStore()}
	leadID := "conv_lead"
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "conv1",
		"leaders":              []string{leadID},
		"orchestration_policy": policy,
		"permission_tier":      permTier,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "tasks.trust", []string{"box|/code/app|edit"}); err != nil {
		t.Fatal(err)
	}
	s, h := newReadonlyFollowupServiceStore(t, st)
	t.Cleanup(func() { s.Close() })

	h.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: permTier, Cwd: "/home/server/.persona/assistant"},
		proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: permTier, Cwd: "/home/server/.persona/assistant"},
	)
	h.setConvItems("conv1", interactiveTurn())
	h.setConvItems(leadID, interactiveTurn())
	// Re-save assistant settings through HTTP PUT so the supervisor registry syncs the direction leader seat.
	// Note: permission_tier="bypassPermissions" implies autonomous orchestration; pass permission_tier only when
	// it does not override the requested policy.
	putBody := map[string]any{
		"machine_id":           "server",
		"main":                 "conv1",
		"leaders":              []string{leadID},
		"orchestration_policy": policy,
		"confirm_autonomous":   true,
	}
	if policy == "autonomous" || permTier != "bypassPermissions" {
		putBody["permission_tier"] = permTier
	}
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant?manager=assistant", putBody)

	startsBefore := h.cleanupStarts()
	out, err := runToolJSON(t, s, leadID, "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Check cluster status read-only",
		"goal":       "Inspect status without modifying files",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/app",
		"workspace":  "none",
		"why":        "box has the tooling",
		"prompt":     "Inspect status read-only and report findings.",
		"done_when":  []string{"Status reported"},
		"readonly":   true,
		"capability": "readonly",
	}}})
	if err != nil {
		t.Fatalf("readonly task_plan failed: %v (%s)", err, out)
	}
	var todoID, roSess string
	waitWorkspaceCond(t, "readonly worker linked", func() bool {
		if h.cleanupStarts() <= startsBefore {
			return false
		}
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var resp struct {
			Todos []struct {
				ID     string `json:"id"`
				Title  string `json:"title"`
				Agents []struct {
					SessionID string `json:"session_id"`
				} `json:"agents"`
			} `json:"todos"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return false
		}
		for _, td := range resp.Todos {
			if td.Title == "Check cluster status read-only" && len(td.Agents) == 1 && td.Agents[0].SessionID != "" {
				todoID = td.ID
				roSess = td.Agents[0].SessionID
				return true
			}
		}
		return false
	})

	h.resumeFakeHub.mu.Lock()
	for i := range h.resumeFakeHub.sessions["box"] {
		if h.resumeFakeHub.sessions["box"][i].SessionID == roSess {
			h.resumeFakeHub.sessions["box"][i].Launcher = "claude"
			// Predecessor reported blocked and is still alive & idle (not exited/stopped).
			h.resumeFakeHub.sessions["box"][i].Status = proto.StatusIdle
			h.resumeFakeHub.sessions["box"][i].State = proto.StateIdle
		}
	}
	h.resumeFakeHub.mu.Unlock()

	h.setConvItems(leadID, turn)
	st.auditWrites.Store(0)
	return &autonomousReadonlyContFixture{
		t:      t,
		s:      s,
		h:      h,
		st:     st,
		leadID: leadID,
		todoID: todoID,
		roSess: roSess,
		starts: h.cleanupStarts(),
	}
}

func (f *autonomousReadonlyContFixture) continueTask() map[string]any {
	return map[string]any{
		"title":         "Continue cluster check with full CLI access",
		"role":          "worker",
		"machine":       "box",
		"cwd":           "/code/app",
		"workspace":     "none",
		"launcher":      "claude",
		"capability":    "full",
		"permission":    "bypassPermissions",
		"readonly":      false,
		"continues":     f.todoID,
		"continues_why": "Read-only sandbox blocked required external CLI; continue with full access",
		"prompt":        "Run the external CLI checks and report the complete status.",
	}
}

func (f *autonomousReadonlyContFixture) plan(ctx context.Context, task map[string]any) (string, error) {
	f.t.Helper()
	args, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		f.t.Fatal(err)
	}
	res := f.s.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: f.leadID, Name: "task_plan", Arguments: args})
	text := toolResultText(res)
	if res.IsError {
		return text, &toolErr{msg: text}
	}
	return text, nil
}

type toolErr struct{ msg string }

func (e *toolErr) Error() string { return e.msg }

func (f *autonomousReadonlyContFixture) assertAutoStarted(ctx context.Context, task map[string]any) {
	f.t.Helper()
	out, err := f.plan(ctx, task)
	if err != nil || !strings.Contains(out, "automatic start initiated") {
		f.t.Fatalf("expected automatic start without Start card, got err=%v out=%s", err, out)
	}
	if strings.Contains(out, "Start on its card") {
		f.t.Fatalf("unexpected Start card response: %s", out)
	}
	waitWorkspaceCond(f.t, "writable continuation worker started", func() bool {
		return f.h.cleanupStarts() == f.starts+1
	})
	if got := f.st.auditWrites.Load(); got < 1 {
		f.t.Fatalf("expected autonomous audit write >= 1, got %d", got)
	}
	list, err := autonomy.NewEngine().List(f.t.Context(), f.st, autonomy.NewListFilter(20))
	if err != nil {
		f.t.Fatal(err)
	}
	found := false
	for _, entry := range list.Entries {
		if entry.ActionKind == assistantwire.AutonomousActionTaskPlan && entry.ToolName == "task_plan" {
			found = true
			break
		}
	}
	if !found {
		f.t.Fatalf("missing task_plan autonomous audit entry: %+v", list.Entries)
	}
	// Verify the predecessor read-only session was cleanly released and a replacement is active on the same todo.
	waitWorkspaceCond(f.t, "continuation linked to original todo", func() bool {
		code, body := resumeHTTPJSON(f.t, f.s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var resp struct {
			Todos []struct {
				ID     string `json:"id"`
				Agents []struct {
					SessionID  string     `json:"session_id"`
					ReleasedAt *time.Time `json:"released_at"`
				} `json:"agents"`
			} `json:"todos"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return false
		}
		for _, td := range resp.Todos {
			if td.ID != f.todoID || len(td.Agents) < 2 {
				continue
			}
			var releasedOld, activeNew bool
			for _, a := range td.Agents {
				if a.SessionID == f.roSess && a.ReleasedAt != nil {
					releasedOld = true
				}
				if a.SessionID != f.roSess && a.ReleasedAt == nil {
					activeNew = true
				}
			}
			if releasedOld && activeNew {
				return true
			}
		}
		return false
	})
}

func (f *autonomousReadonlyContFixture) assertWaitsForStart(ctx context.Context, task map[string]any) {
	f.t.Helper()
	out, err := f.plan(ctx, task)
	if err != nil || !strings.Contains(out, "Start on its card") {
		f.t.Fatalf("expected Start card gate, got err=%v out=%s", err, out)
	}
	if got := f.h.cleanupStarts(); got != f.starts {
		f.t.Fatalf("expected no automatic worker start, got %d (was %d)", got, f.starts)
	}
}

func TestAutonomousReadonlyContinuationSupervisionAndInteractive(t *testing.T) {
	t.Run("autonomous_supervision_turn_live_idle_predecessor_auto_starts_with_audit", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
		f.assertAutoStarted(t.Context(), f.continueTask())
	})

	t.Run("autonomous_supervision_turn_capability_full_only_omitting_permission_auto_starts_with_audit", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
		task := f.continueTask()
		delete(task, "permission")
		f.assertAutoStarted(t.Context(), task)
	})

	t.Run("autonomous_interactive_turn_live_idle_predecessor_auto_starts_with_audit", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", interactiveTurn())
		f.assertAutoStarted(t.Context(), f.continueTask())
	})

	t.Run("guided_supervision_turn_still_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "guided", "bypassPermissions", reviewTurn())
		f.assertWaitsForStart(t.Context(), f.continueTask())
	})

	t.Run("guided_interactive_turn_live_predecessor_still_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "guided", "bypassPermissions", interactiveTurn())
		f.assertWaitsForStart(t.Context(), f.continueTask())
	})
}

func TestAutonomousReadonlyContinuationHardBoundaries(t *testing.T) {
	t.Run("tainted_external_data_turn_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
		f.assertWaitsForStart(autonomy.WithExternalDataTurnContext(t.Context()), f.continueTask())
	})

	t.Run("irreversible_owner_step_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
		task := f.continueTask()
		task["owner_step"] = "irreversible"
		f.assertWaitsForStart(t.Context(), task)
	})

	t.Run("standing_revoked_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
		if err := f.st.PutSetting(t.Context(), "assistant.standing_authorizations", map[string]any{
			"revision":       1,
			"revoked_scopes": []map[string]string{{"machine_id": "box", "directory": "/code/app"}},
		}); err != nil {
			t.Fatal(err)
		}
		f.assertWaitsForStart(t.Context(), f.continueTask())
	})

	t.Run("unknown_turn_provenance_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
		f.h.setConvItems(f.leadID)
		f.assertWaitsForStart(t.Context(), f.continueTask())
	})

	t.Run("caller_ceiling_insufficient_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "default", reviewTurn())
		f.h.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "default", Cwd: "/home/server/.persona/assistant"},
			proto.Session{SessionID: f.leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "plan", Cwd: "/home/server/.persona/assistant"},
		)
		f.assertWaitsForStart(t.Context(), f.continueTask())
	})

	t.Run("private_space_requires_start_card", func(t *testing.T) {
		f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
		f.h.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions", Cwd: "/home/server/.persona/assistant"},
			proto.Session{SessionID: f.leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions", Space: "private", Cwd: "/home/server/.persona/assistant"},
		)
		f.assertWaitsForStart(t.Context(), f.continueTask())
	})
}

func TestAutonomousReadonlyContinuationPredecessorApprovalBlocker(t *testing.T) {
	f := newAutonomousReadonlyContFixture(t, "autonomous", "bypassPermissions", reviewTurn())
	f.h.resumeFakeHub.mu.Lock()
	for i := range f.h.resumeFakeHub.sessions["box"] {
		if f.h.resumeFakeHub.sessions["box"][i].SessionID == f.roSess {
			f.h.resumeFakeHub.sessions["box"][i].PendingInteractions = 1
		}
	}
	f.h.resumeFakeHub.mu.Unlock()
	out, err := f.plan(t.Context(), f.continueTask())
	if err == nil || !strings.Contains(out, "unresolved approval") {
		f.t.Fatalf("expected unresolved approval refusal, got err=%v out=%s", err, out)
	}
	if got := f.h.cleanupStarts(); got != f.starts {
		f.t.Fatalf("expected no worker start when predecessor has pending approval, got %d", got)
	}
}
