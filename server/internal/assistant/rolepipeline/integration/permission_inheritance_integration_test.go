package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice/choicetest"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type rolePermEnv struct {
	svc *assistant.Service
	hub *roleBoundaryHub
	st  *roleBoundaryStore
}

// The manager reads a tool caller from its connected computer's inventory.
type roleCallerDevices struct {
	*devices.Devices
	callers []proto.Session
}

func (d roleCallerDevices) Summary(machine string) (devices.Summary, bool) {
	for _, row := range d.callers {
		if row.MachineID == machine && !row.Assistant {
			return devices.Summary{ID: machine, Name: machine}, true
		}
	}
	return d.Devices.Summary(machine)
}

func (d roleCallerDevices) Session(machine, id string) (proto.Session, bool) {
	for _, row := range d.callers {
		if row.MachineID == machine && row.SessionID == id {
			return row, true
		}
	}
	return d.Devices.Session(machine, id)
}

func newRolePermEnv(t *testing.T, globalTier string, roles map[string]assistantwire.ModelTier, sessions []proto.Session) *rolePermEnv {
	t.Helper()
	ctx := context.Background()
	hub := &roleBoundaryHub{boundaryCapable: true, startCh: make(chan struct{}, 16)}
	if len(sessions) == 0 {
		sessions = []proto.Session{{
			SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
			Cwd: "/home/server/.persona/assistant", PermissionMode: globalTier,
		}}
	}
	hub.setSessions(sessions)
	mem := &platformtest.MemStore{}
	on := true
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", Features: choicetest.Trial("collaboration_roles", on), Prompt: standardPrompt(),
		Permissions: savedtest.With(permissions.Settings{}, "permission_tier", globalTier, "default_permission_mode", globalTier),
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
	st := newRoleBoundaryStore(mem)
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: roleCallerDevices{devices.New(devices.Options{}), sessions}, Store: func() assistant.Store { return st },
		Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant",
	})
	return &rolePermEnv{svc: svc, hub: hub, st: st}
}

func (e *rolePermEnv) planAndStart(t *testing.T, conv string, task map[string]any) {
	t.Helper()
	e.start(e.plan(t, conv, task))
}

// plan returns the id of a plan for task.
func (e *rolePermEnv) plan(t *testing.T, conv string, task map[string]any) string {
	t.Helper()
	receipt := e.planReceipt(t, conv, task)
	planID := rpPlanIDRe.FindString(receipt)
	if planID == "" {
		t.Fatalf("missing plan id in output: %s", receipt)
	}
	return planID
}

// planReceipt returns what task_plan answers for task.
func (e *rolePermEnv) planReceipt(t *testing.T, conv string, task map[string]any) string {
	t.Helper()
	ctx := context.Background()
	args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	res := e.svc.Tool(ctx, assistant.ToolCall{
		Name: "task_plan", MachineID: "server", SessionID: conv, Arguments: args,
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %s", toolResultText(res))
	}
	return toolResultText(res)
}

func (e *rolePermEnv) start(planID string) {
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	startReq.Header.Set(assistantwire.ManagerHeader, "assistant")
	startReq.Header.Set(assistantwire.RoleHeader, "full")
	sw := httptest.NewRecorder()
	e.svc.ServeHTTP(sw, startReq)
}

// reportStageDone reports as the stage's Agent does: after the task and the pipeline recorded it, and with the answer back
// before the next Agent has started.
func (e *rolePermEnv) reportStageDone(t *testing.T, sessionID string, body map[string]any) {
	t.Helper()
	waitLinkedSession(t, e.svc, e.hub, sessionID)
	e.waitRecorded(t, sessionID)
	defer e.hub.holdStarts()()
	rawArgs, _ := json.Marshal(body)
	mcpReq, _ := json.Marshal(map[string]any{
		"session_id": sessionID, "name": "report_to_supervisor",
		"args": json.RawMessage(rawArgs), "assistant": false,
	})
	rawOut, handled, err := e.svc.NodeRequest(context.Background(), "box", "mcp.call", mcpReq)
	if err != nil || !handled {
		t.Fatalf("report_to_supervisor failed: handled=%t err=%v", handled, err)
	}
	if repRes, ok := rawOut.(proto.ToolResult); !ok || repRes.IsError || !strings.HasPrefix(toolResultText(repRes), "Collaboration pipeline: ") {
		t.Fatalf("the pipeline did not take the report: %#v", rawOut)
	}
}

// waitRecorded waits until the pipeline has recorded sessionID as the Agent of its stage.
func (e *rolePermEnv) waitRecorded(t *testing.T, sessionID string) {
	t.Helper()
	tick, timeout := time.NewTicker(2*time.Millisecond), time.NewTimer(5*time.Second)
	defer tick.Stop()
	defer timeout.Stop()
	for !e.st.recordedStage(t, sessionID) {
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatalf("the pipeline never recorded %s as a stage's Agent", sessionID)
		}
	}
}

func TestRolePipelineWritableStageInheritsGlobalFullAccess(t *testing.T) {
	roles := map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
		"dev":         {Launcher: "claude", DisplayName: "Developer"},
		"review":      {Launcher: "claude", DisplayName: "Reviewer", Readonly: true},
	}
	env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)

	env.planAndStart(t, "conv1", map[string]any{
		"title": "Full access pipeline", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repo", "user_requested": true,
		"prompt": "Investigate, implement, and review.", "done_when": []string{"Fixed and reviewed"},
		"role_pipeline": map[string]any{
			"enabled": true,
			"stages": []map[string]any{
				{"role": "@codeinsight", "prompt": "Investigate the bug.", "readonly": true},
				{"role": "@dev", "prompt": "Implement the fix."},
				{"role": "@review", "prompt": "Review the fix.", "readonly": true},
			},
		},
	})

	// Stage 0 (readonly) runs with prompt constraint without enforce_readonly.
	env.hub.waitStarts(t, 1)
	waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
	s0 := env.hub.startAt(0)
	if s0["enforce_readonly"] != nil {
		t.Fatalf("stage 0 readonly params = %+v, want no enforce_readonly", s0)
	}

	// Handoff Stage 0 (readonly) -> Stage 1 (writable @dev) must inherit global Full access (bypassPermissions),
	// not downgrade to workspace/acceptEdits.
	env.reportStageDone(t, "rp-sess-1", map[string]any{
		"kind": "done", "text": "Root cause found.", "artifact_ref": "findings.md", "findings": []string{},
	})
	env.hub.waitStarts(t, 2)
	waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
	s1 := env.hub.startAt(1)
	if s1["permission_mode"] != proto.ModeBypass || s1["readonly"] == true || s1["enforce_readonly"] == true {
		t.Fatalf("stage 1 writable params = %+v, want permission_mode=bypassPermissions without readonly", s1)
	}

	// Handoff Stage 1 (writable) -> Stage 2 (readonly @review) uses prompt constraint without enforce_readonly.
	head := strings.Repeat("b", 40)
	env.reportStageDone(t, "rp-sess-2", map[string]any{
		"kind": "done", "text": "Fix implemented.", "head": head, "findings": []string{},
	})
	env.hub.waitStarts(t, 3)
	waitLinkedSession(t, env.svc, env.hub, "rp-sess-3")
	s2 := env.hub.startAt(2)
	if s2["enforce_readonly"] != nil || s2["readonly"] != true {
		t.Fatalf("stage 2 readonly params = %+v, want readonly=true without enforce_readonly", s2)
	}
}

func TestRolePipelineWritableStageRespectsExplicitRestrictionsAndLowerTiers(t *testing.T) {
	t.Run("bare workspace capability on plan inherits global full access when unrestricted", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Bare workspace pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Routine writable edit.", "done_when": []string{"Updated"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Read first.", "readonly": true},
					{"role": "@dev", "prompt": "Edit inheriting global full access."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] != proto.ModeBypass || s1["enforce_readonly"] == true {
			t.Fatalf("bare workspace pipeline stage 1 params = %+v, want permission_mode=bypassPermissions", s1)
		}
	})

	t.Run("explicit acceptEdits permission with workspace capability stays acceptEdits under global full access", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Workspace narrowed pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"permission": string(proto.DriverPermissionModeAcceptEdits),
			"why":        "box has the repo", "user_requested": true,
			"prompt": "Narrowed edit.", "done_when": []string{"Updated"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Read first.", "readonly": true},
					{"role": "@dev", "prompt": "Edit with workspace cap."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("explicit acceptEdits pipeline stage 1 permission_mode = %v, want acceptEdits (params=%+v)", s1["permission_mode"], s1)
		}
	})

	t.Run("explicit role PermissionMode is not escalated by global full access", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer", PermissionMode: string(proto.DriverPermissionModeAcceptEdits)},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Role-capped pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Respect role mode.", "done_when": []string{"Updated"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Read first.", "readonly": true},
					{"role": "@dev", "prompt": "Edit with role cap."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("role-capped stage 1 permission_mode = %v, want acceptEdits (params=%+v)", s1["permission_mode"], s1)
		}
	})

	t.Run("non-full global tier never escalates writable stage to bypassPermissions", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
		}
		env := newRolePermEnv(t, dispatchcap.TierAcceptEdits, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "AcceptEdits tier pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Keep tier.", "done_when": []string{"Updated"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Read first.", "readonly": true},
					{"role": "@dev", "prompt": "Edit under acceptEdits tier."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("non-full global tier escalated stage 1 to bypassPermissions: %+v", s1)
		}
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("acceptEdits tier stage 1 permission_mode = %v, want acceptEdits (params=%+v)", s1["permission_mode"], s1)
		}
	})

	t.Run("rework after review preserves inherited full access without downgrading to acceptEdits", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
			"review":      {Launcher: "claude", DisplayName: "Reviewer", Readonly: true},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Rework full access pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Investigate, fix, review, rework.", "done_when": []string{"All checks pass"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate.", "readonly": true},
					{"role": "@dev", "prompt": "Implement."},
					{"role": "@review", "prompt": "Review.", "readonly": true},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Found root cause.", "artifact_ref": "findings.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		head := strings.Repeat("c", 40)
		env.reportStageDone(t, "rp-sess-2", map[string]any{
			"kind": "done", "text": "Implemented.", "head": head, "findings": []string{},
		})
		env.hub.waitStarts(t, 3)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-3")
		// Reviewer requests changes -> rework back to Stage 1 (@dev).
		env.reportStageDone(t, "rp-sess-3", map[string]any{
			"kind": "done", "text": "Needs cleanup.", "head": head, "verdict": assistantwire.RoleVerdictChanges,
			"findings": []map[string]any{{"id": "f1", "summary": "Fix edge case", "next": "Handle nil input", "source": "review"}},
		})
		env.hub.waitStarts(t, 4)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-4")
		sRework := env.hub.startAt(3)
		if sRework["permission_mode"] != proto.ModeBypass || sRework["enforce_readonly"] == true {
			t.Fatalf("rework writer params = %+v, want permission_mode=bypassPermissions", sRework)
		}
	})

	// A read-only Agent linked to a to-do that may already write lowers nothing. Where only read-only work was ever
	// granted, a pipeline put on the to-do later must not write with full access unasked.
	writer := map[string]any{"prompt": "Implement."}
	reader := map[string]any{"prompt": "Investigate.", "tier": "@codeinsight", "capability": "readonly"}
	for _, tc := range []struct {
		name  string
		prior []map[string]any
		want  string
	}{
		{"a read-only Agent linked after a bypass writer does not lower a pipeline or its rework", []map[string]any{writer, reader}, proto.ModeBypass},
		{"a pipeline on a to-do with only read-only history stays restricted", []map[string]any{reader}, string(proto.DriverPermissionModeAcceptEdits)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRolePermEnv(t, dispatchcap.TierFullAccess, map[string]assistantwire.ModelTier{
				"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
				"dev":         {Launcher: "claude", DisplayName: "Developer"},
				"review":      {Launcher: "claude", DisplayName: "Reviewer", Readonly: true},
			}, nil)
			n := 0 // Agents started
			next := func() string {
				t.Helper()
				n++
				env.hub.waitStarts(t, n)
				return fmt.Sprintf("rp-sess-%d", n)
			}
			agentStart := func(in map[string]any) {
				t.Helper()
				args := map[string]any{"machine": "box", "cwd": "/code/app"}
				maps.Copy(args, in)
				if n > 0 {
					args["todo_id"] = firstTodoIDInList(t, env.svc)
				}
				raw, _ := json.Marshal(args)
				res := env.svc.Tool(context.Background(), assistant.ToolCall{Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: raw})
				if res.IsError {
					t.Fatalf("agent_start failed: %s", toolResultText(res))
				}
			}
			wantWriter := func(what string) {
				t.Helper()
				if got := env.hub.startAt(n - 1)["permission_mode"]; got != tc.want {
					t.Errorf("%s permission_mode = %v, want %s", what, got, tc.want)
				}
			}
			for _, prior := range tc.prior {
				agentStart(prior)
				waitLinkedSession(t, env.svc, env.hub, next())
			}
			agentStart(map[string]any{"prompt": "Confirm, fix and review.", "role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Confirm the cause.", "readonly": true},
					{"role": "@dev", "prompt": "Implement."},
					{"role": "@review", "prompt": "Review.", "readonly": true},
				},
			}})
			env.reportStageDone(t, next(), map[string]any{"kind": "done", "text": "Confirmed.", "artifact_ref": "findings.md", "findings": []string{}})
			dev, head := next(), strings.Repeat("d", 40)
			wantWriter("writer")
			env.reportStageDone(t, dev, map[string]any{"kind": "done", "text": "Implemented.", "head": head})
			env.reportStageDone(t, next(), map[string]any{
				"kind": "done", "text": "Needs cleanup.", "head": head, "verdict": assistantwire.RoleVerdictChanges,
				"evidence": []string{"nil input is not handled"},
			})
			next()
			wantWriter("rework writer")
		})
	}

	// Before any writer ran, the writable plan in force lets a read-only Agent linked meanwhile lower nothing, unless an
	// older plan gave the to-do read-only work: that Agent may be its, and nobody approved writes after it.
	for _, tc := range []struct {
		name    string
		older   map[string]any // the to-do's task in an older started plan
		readErr error
		want    string
	}{
		{"a read-only Agent linked to a writable plan does not lower its writer", nil, nil, proto.ModeBypass},
		{"nor does an older writable plan", map[string]any{"title": "Older work"}, nil, proto.ModeBypass},
		{"an older read-only plan keeps the writable plan's writer restricted", map[string]any{"title": "Older look", "readonly": true, "capability": "readonly"}, nil, string(proto.DriverPermissionModeAcceptEdits)},
		{"unread older plans keep the writable plan's writer restricted", nil, errors.New("store is down"), string(proto.DriverPermissionModeAcceptEdits)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRolePermEnv(t, dispatchcap.TierFullAccess, map[string]assistantwire.ModelTier{
				"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
				"dev":         {Launcher: "claude", DisplayName: "Developer"},
			}, nil)
			env.startPipeline(t, map[string]any{"role": "@codeinsight", "prompt": "Investigate.", "readonly": true}, map[string]any{"role": "@dev", "prompt": "Implement."})
			env.waitStage(t, 1)
			todoID := firstTodoIDInList(t, env.svc)
			env.waitRecorded(t, "rp-sess-1")
			env.setting(t, `{"collaboration_roles":false}`) // while on, the Agent would be bound to the stage that runs
			args, _ := json.Marshal(map[string]any{"machine": "box", "cwd": "/code/app", "todo_id": todoID, "capability": "readonly", "prompt": "List the callers."})
			if res := env.svc.Tool(context.Background(), assistant.ToolCall{Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: args}); res.IsError {
				t.Fatalf("agent_start failed: %s", toolResultText(res))
			}
			env.waitStage(t, 2)
			// It is done and taken off, and the stage's Agent is put back. The to-do keeps both links.
			for _, c := range [][2]string{{http.MethodDelete, "rp-sess-2"}, {http.MethodPut, "rp-sess-1"}} {
				req := httptest.NewRequest(c[0], "/api/v1/todos/"+todoID+"/agents/box/"+c[1], nil)
				req.Header.Set(assistantwire.ManagerHeader, "assistant")
				req.Header.Set(assistantwire.RoleHeader, "full")
				w := httptest.NewRecorder()
				if env.svc.ServeHTTP(w, req); w.Code != http.StatusOK {
					t.Fatalf("%s %s = %d %s", c[0], c[1], w.Code, w.Body)
				}
			}
			env.setting(t, `{"collaboration_roles":true}`)
			if tc.older != nil {
				tc.older["todo_id"] = todoID
				tasks, _ := json.Marshal([]map[string]any{tc.older})
				at := time.Now().UTC().Add(-2 * time.Hour)
				if err := env.st.CreateTaskPlan(context.Background(), db.TaskPlanRow{ID: "plan_older", Conversation: "conv1", State: "started", Tasks: tasks, CreatedAt: at, UpdatedAt: at}); err != nil {
					t.Fatal(err)
				}
			}
			env.st.mu.Lock()
			env.st.startsErr = tc.readErr
			env.st.mu.Unlock()
			env.reportStageDone(t, "rp-sess-1", map[string]any{"kind": "done", "text": "Found it.", "artifact_ref": "findings.md", "findings": []string{}})
			env.hub.waitStarts(t, 3)
			if got := env.hub.startAt(2)["permission_mode"]; got != tc.want {
				t.Fatalf("writer permission_mode = %v, want %s", got, tc.want)
			}
		})
	}

	t.Run("guest/meeting conversation never escalates writable stage under global full access", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
		}
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "guest-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", Origin: assistant.OriginMeeting, PermissionMode: dispatchcap.TierFullAccess},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, sessions)
		env.planAndStart(t, "guest-conv", map[string]any{
			"title": "Guest pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Guest request.", "done_when": []string{"Done"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate.", "readonly": true},
					{"role": "@dev", "prompt": "Implement."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("guest/meeting conversation escalated stage 1 to bypassPermissions: %+v", s1)
		}
	})
}

type disableRolesAfterPipelineCreateStore struct {
	*roleBoundaryStore
	once      sync.Once
	triggered bool
	disable   func()
}

func (s *disableRolesAfterPipelineCreateStore) PutTodoRolePipeline(ctx context.Context, id string, pipeline json.RawMessage, expected int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	row, err := s.roleBoundaryStore.PutTodoRolePipeline(ctx, id, pipeline, expected, at)
	if err == nil && s.disable != nil {
		s.once.Do(func() {
			s.triggered = true
			s.disable()
		})
	}
	return row, err
}

// Regression for #42506 P2: when collaboration_roles is turned off after the Stage 0 pipeline document is created
// and before startPlanWithReleaseOptions prepares the preserved Stage 0 launch, admission must not re-read a nil
// pipeline and panic; it reuses the created pipeline document and renders Stage 0 cleanly.
func TestRolePipelineInitialStageDoesNotPanicWhenCollaborationRolesDisabledBeforeStart(t *testing.T) {
	ctx := context.Background()
	roles := map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
		"dev":         {Launcher: "claude", DisplayName: "Developer"},
	}
	hub := &roleBoundaryHub{boundaryCapable: true, startCh: make(chan struct{}, 16)}
	hub.setSessions([]proto.Session{{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess,
	}})
	mem := &platformtest.MemStore{}
	on, off := true, false
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", Features: choicetest.Trial("collaboration_roles", on), Prompt: standardPrompt(),
		Permissions: savedtest.With(permissions.Settings{}, "permission_tier", dispatchcap.TierFullAccess, "default_permission_mode", dispatchcap.TierFullAccess),
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
	baseStore := newRoleBoundaryStore(mem)
	hookStore := &disableRolesAfterPipelineCreateStore{roleBoundaryStore: baseStore}
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return hookStore },
		Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant",
	})
	// Turn off collaboration_roles immediately after PutTodoRolePipeline succeeds (after Stage 0 creation, before L711).
	hookStore.disable = func() {
		if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
			MachineID: "server", Main: "conv1", Features: choicetest.Trial("collaboration_roles", off), Prompt: standardPrompt(),
			Permissions: savedtest.With(permissions.Settings{}, "permission_tier", dispatchcap.TierFullAccess, "default_permission_mode", dispatchcap.TierFullAccess),
		}); err != nil {
			t.Errorf("disable collaboration_roles: %v", err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/settings", strings.NewReader(`{"collaboration_roles":false}`))
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		svc.ServeHTTP(httptest.NewRecorder(), req)
	}

	env := &rolePermEnv{svc: svc, hub: hub, st: baseStore}
	env.planAndStart(t, "conv1", map[string]any{
		"title": "Toggle off mid-start", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repo", "user_requested": true,
		"prompt": "Investigate then fix.", "done_when": []string{"Fixed"},
		"role_pipeline": map[string]any{
			"enabled": true,
			"stages": []map[string]any{
				{"role": "@codeinsight", "prompt": "Investigate Stage 0 carefully.", "readonly": true},
				{"role": "@dev", "prompt": "Implement the fix."},
			},
		},
	})

	if !hookStore.triggered {
		t.Fatal("expected PutTodoRolePipeline hook to disable collaboration_roles before initial stage launch")
	}
	hub.waitStarts(t, 1)
	s0 := hub.startAt(0)
	if s0["enforce_readonly"] != nil {
		t.Fatalf("stage 0 readonly params = %+v, want no enforce_readonly", s0)
	}
	prompt, _ := s0["prompt"].(string)
	if !strings.Contains(prompt, "Investigate Stage 0 carefully.") {
		t.Fatalf("stage 0 prompt missing rendered stage message: %q", prompt)
	}
}

// Regression for #45010: under explicitly configured global Full access (permission_tier=bypassPermissions),
// a bare `capability: "workspace"` without an explicit lower `permission` must not silently downgrade routine
// writable dispatches (task_plan, agent_start, leader_task_plan) to Claude acceptEdits, while explicit narrowing
// (`permission: "acceptEdits"`), non-Full-Access tiers, restricted/guest callers, and read-only tasks stay fail-closed.
func TestBareWorkspaceCapabilityInheritsGlobalFullAccessAcrossDispatches(t *testing.T) {
	roles := map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
		"dev":         {Launcher: "claude", DisplayName: "Developer"},
	}

	t.Run("task_plan bare capability=workspace inherits bypassPermissions under global full access", func(t *testing.T) {
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Verify compatibility", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Run compatibility checks.", "done_when": []string{"Checks verified"},
		})
		env.hub.waitStarts(t, 1)
		s0 := env.hub.startAt(0)
		if s0["permission_mode"] != proto.ModeBypass || s0["enforce_readonly"] == true {
			t.Fatalf("task_plan bare workspace params = %+v, want permission_mode=bypassPermissions", s0)
		}
	})

	t.Run("task_plan explicit permission=acceptEdits with capability=workspace stays acceptEdits", func(t *testing.T) {
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Explicitly narrowed", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"capability": "workspace", "permission": string(proto.DriverPermissionModeAcceptEdits),
			"why": "box has the repo", "user_requested": true,
			"prompt": "Edit with acceptEdits.", "done_when": []string{"Updated"},
		})
		env.hub.waitStarts(t, 1)
		s0 := env.hub.startAt(0)
		if s0["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("explicit acceptEdits params = %+v, want permission_mode=acceptEdits", s0)
		}
	})

	t.Run("task_plan bare capability=workspace under non-full global tier stays acceptEdits", func(t *testing.T) {
		env := newRolePermEnv(t, dispatchcap.TierAcceptEdits, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "AcceptEdits tier task", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Edit under acceptEdits tier.", "done_when": []string{"Updated"},
		})
		env.hub.waitStarts(t, 1)
		s0 := env.hub.startAt(0)
		if s0["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("non-full tier bare workspace params = %+v, want permission_mode=acceptEdits", s0)
		}
	})

	t.Run("task_plan bare capability=workspace from guest/meeting caller stays acceptEdits", func(t *testing.T) {
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "guest-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", Origin: assistant.OriginMeeting, PermissionMode: dispatchcap.TierFullAccess},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, sessions)
		if err := env.st.PutSetting(context.Background(), "assistant.origins", map[string]any{
			"guest-conv": map[string]any{"origin": assistant.OriginMeeting, "machine_id": "server", "by": "start"},
		}); err != nil {
			t.Fatal(err)
		}
		env.planAndStart(t, "guest-conv", map[string]any{
			"title": "Guest bare workspace", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Guest edit.", "done_when": []string{"Updated"},
		})
		env.hub.waitStarts(t, 1)
		s0 := env.hub.startAt(0)
		if s0["permission_mode"] == proto.ModeBypass {
			t.Fatalf("guest/meeting bare workspace escalated to bypassPermissions: %+v", s0)
		}
		if s0["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("guest/meeting bare workspace params = %+v, want permission_mode=acceptEdits", s0)
		}
	})

	t.Run("task_plan bare capability=workspace on readonly role is still refused", func(t *testing.T) {
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": "Readonly role write", "readonly": false, "role": "worker", "tier": "@codeinsight",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Attempt write.", "done_when": []string{"Updated"},
		}}})
		res := env.svc.Tool(context.Background(), assistant.ToolCall{
			Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: args,
		})
		if !res.IsError {
			t.Fatalf("expected readonly role to refuse bare capability=workspace, got: %s", toolResultText(res))
		}
	})

	t.Run("agent_start bare capability=workspace inherits bypassPermissions and still refuses readonly role", func(t *testing.T) {
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		// Readonly role must still refuse bare capability=workspace before normalization.
		roArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@codeinsight",
			"capability": "workspace", "prompt": "Should fail on readonly role.",
		})
		roRes := env.svc.Tool(context.Background(), assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: roArgs,
		})
		if !roRes.IsError {
			t.Fatalf("expected agent_start on readonly role to refuse capability=workspace, got: %s", toolResultText(roRes))
		}

		// Unrestricted writable role inherits global Full access.
		okArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@dev",
			"capability": "workspace", "prompt": "Run verification script.",
		})
		okRes := env.svc.Tool(context.Background(), assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: okArgs,
		})
		if okRes.IsError {
			t.Fatalf("agent_start failed: %s", toolResultText(okRes))
		}
		env.hub.waitStarts(t, 1)
		s0 := env.hub.startAt(0)
		if s0["permission_mode"] != proto.ModeBypass {
			t.Fatalf("agent_start bare workspace params = %+v, want permission_mode=bypassPermissions", s0)
		}
	})

	t.Run("leader_task_plan decodes capability=workspace and inherits bypassPermissions under global full access", func(t *testing.T) {
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		// First start a task leader so leader_task_plan is authorized.
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Lead task", "readonly": false, "role": "leader",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Coordinate workers.", "done_when": []string{"Workers finished"},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")

		// Leader calls task_plan with bare capability="workspace".
		workerArgs, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": "Subtask check", "prompt": "Run checks.", "role": "worker",
			"readonly": false, "capability": "workspace", "done_when": []string{"Checked"},
		}}})
		mcpReq, _ := json.Marshal(map[string]any{
			"session_id": "rp-sess-1", "name": "task_plan",
			"args": json.RawMessage(workerArgs), "assistant": false,
		})
		rawOut, handled, err := env.svc.NodeRequest(context.Background(), "box", "mcp.call", mcpReq)
		if err != nil || !handled {
			t.Fatalf("leader task_plan failed: handled=%t err=%v", handled, err)
		}
		if res, ok := rawOut.(proto.ToolResult); !ok || res.IsError {
			t.Fatalf("leader task_plan returned error: %#v", rawOut)
		}
		env.hub.waitStarts(t, 2)
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] != proto.ModeBypass {
			t.Fatalf("leader worker bare workspace params = %+v, want permission_mode=bypassPermissions", s1)
		}
	})

	t.Run("dispatch_start bare capability=workspace inherits bypassPermissions when caller has full ceiling", func(t *testing.T) {
		ctx := context.Background()
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "caller-full", MachineID: "server", Assistant: false, Status: proto.StatusWorking, Cwd: "/code/app", Launcher: "claude", Agent: "claude", PermissionMode: proto.ModeBypass},
			{SessionID: "caller-ws", MachineID: "server", Assistant: false, Status: proto.StatusWorking, Cwd: "/code/app", Launcher: "claude", Agent: "claude", PermissionMode: string(proto.DriverPermissionModeAcceptEdits)},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, sessions)
		env.hub.dispatchEnabled = true
		// Full-ceiling caller passing bare capability="workspace" inherits bypassPermissions.
		fullArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "capability": "workspace",
			"prompt": "Run cross-machine check.", "message_id": "msg-full-ws",
		})
		fullProof := proto.SourcePermission{At: time.Now().UTC(), Session: "caller-full", Generation: "synthetic-process-1", Class: "bypass", Digest: proto.SourceCallDigest("dispatch_start", fullArgs)}
		mcpFull, _ := json.Marshal(map[string]any{
			"session_id": "caller-full", "name": "dispatch_start",
			"args": json.RawMessage(fullArgs), "assistant": false, "source_permission": fullProof,
		})
		rawFull, handled, err := env.svc.NodeRequest(ctx, "server", "mcp.call", mcpFull)
		if err != nil || !handled {
			t.Fatalf("dispatch_start (full caller) failed: handled=%t err=%v", handled, err)
		}
		if res, ok := rawFull.(proto.ToolResult); !ok || res.IsError {
			t.Fatalf("dispatch_start (full caller) error: %#v", rawFull)
		}
		env.hub.waitStarts(t, 1)
		s0 := env.hub.startAt(0)
		if s0["permission_mode"] != proto.ModeBypass {
			t.Fatalf("dispatch_start (full caller) bare workspace params = %+v, want permission_mode=bypassPermissions", s0)
		}

		// Workspace-ceiling caller passing capability="workspace" must NOT escalate to bypassPermissions.
		wsArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "capability": "workspace",
			"prompt": "Run capped check.", "message_id": "msg-ws-capped",
		})
		wsProof := proto.SourcePermission{At: time.Now().UTC(), Session: "caller-ws", Generation: "synthetic-process-1", Class: "prompting", Digest: proto.SourceCallDigest("dispatch_start", wsArgs)}
		mcpWS, _ := json.Marshal(map[string]any{
			"session_id": "caller-ws", "name": "dispatch_start",
			"args": json.RawMessage(wsArgs), "assistant": false, "source_permission": wsProof,
		})
		rawWS, handled, err := env.svc.NodeRequest(ctx, "server", "mcp.call", mcpWS)
		if err != nil || !handled {
			t.Fatalf("dispatch_start (ws caller) failed: handled=%t err=%v", handled, err)
		}
		if res, ok := rawWS.(proto.ToolResult); !ok || res.IsError {
			t.Fatalf("dispatch_start (ws caller) error: %#v", rawWS)
		}
		env.hub.waitStarts(t, 2)
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("dispatch_start (ws caller) escalated to bypassPermissions: %+v", s1)
		}
	})

	t.Run("agent_start targeting readonly targetTodo with capability=workspace never inherits bypassPermissions", func(t *testing.T) {
		ctx := context.Background()
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		// Start a read-only Stage 0 role pipeline (confirmation skipped so confirmedExecution returns nil,
		// while todoStage records Readonly=true / ReadonlyOrigin=true).
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Readonly target stage", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Investigate before editing.", "done_when": []string{"Fixed"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate Stage 0 carefully.", "readonly": true},
					{"role": "@dev", "prompt": "Implement the fix."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		todoID := firstTodoIDInList(t, env.svc)

		// Direct agent_start explicitly targeting that read-only todo with bare capability="workspace"
		// must stay fail-closed (acceptEdits, never bypassPermissions).
		roTargetArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@dev",
			"todo_id": todoID, "capability": "workspace",
			"prompt": "Follow up on the read-only task.",
		})
		roTargetRes := env.svc.Tool(ctx, assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: roTargetArgs,
		})
		if roTargetRes.IsError {
			t.Fatalf("agent_start on readonly todo returned unexpected error: %s", toolResultText(roTargetRes))
		}
		env.hub.waitStarts(t, 2)
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("agent_start on readonly targetTodo escalated to bypassPermissions: %+v", s1)
		}
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("agent_start on readonly targetTodo params = %+v, want permission_mode=acceptEdits", s1)
		}
	})

	t.Run("agent_start targeting todo fails closed when readonly stage lookup errors", func(t *testing.T) {
		ctx := context.Background()
		hub := &roleBoundaryHub{boundaryCapable: true, startCh: make(chan struct{}, 16)}
		hub.setSessions([]proto.Session{{
			SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
			Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess,
		}})
		mem := &platformtest.MemStore{}
		on := true
		if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
			MachineID: "server", Main: "conv1", Features: choicetest.Trial("collaboration_roles", on), Prompt: standardPrompt(),
			Permissions: savedtest.With(permissions.Settings{}, "permission_tier", dispatchcap.TierFullAccess, "default_permission_mode", dispatchcap.TierFullAccess),
		}); err != nil {
			t.Fatal(err)
		}
		if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
			Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
			t.Fatal(err)
		}
		st := &failStagesStore{roleBoundaryStore: newRoleBoundaryStore(mem), failStages: true}
		svc := assistant.New(assistant.Options{
			Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return st },
			Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant",
		})
		todoID := createReviewTodo(t, svc, "Stage read failure target")

		args, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@dev",
			"todo_id": todoID, "capability": "workspace",
			"prompt": "Run workspace task while stage ledger fails to load.",
		})
		res := svc.Tool(ctx, assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: args,
		})
		if res.IsError {
			t.Fatalf("agent_start with failing stage read returned unexpected error: %s", toolResultText(res))
		}
		hub.waitStarts(t, 1)
		s0 := hub.startAt(0)
		if s0["permission_mode"] == proto.ModeBypass {
			t.Fatalf("agent_start with failing readonlyStage lookup escalated to bypassPermissions: %+v", s0)
		}
		if s0["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("agent_start with failing readonlyStage lookup params = %+v, want permission_mode=acceptEdits", s0)
		}
	})

	t.Run("agent_start targeting todo with prior standalone readonly agent_start never inherits bypassPermissions", func(t *testing.T) {
		ctx := context.Background()
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		todoID := createReviewTodo(t, env.svc, "Standalone readonly target")

		// First launch a standalone read-only agent_start linked to todoID (writes neither todoStage nor task plan).
		roArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@codeinsight",
			"todo_id": todoID, "capability": "readonly",
			"prompt": "Read-only standalone investigation.",
		})
		roRes := env.svc.Tool(ctx, assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: roArgs,
		})
		if roRes.IsError {
			t.Fatalf("standalone readonly agent_start failed: %s", toolResultText(roRes))
		}
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")

		// A subsequent agent_start targeting the same todo with bare capability="workspace" must stay at acceptEdits.
		wsArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@dev",
			"todo_id": todoID, "capability": "workspace",
			"prompt": "Follow-up workspace task on standalone readonly todo.",
		})
		wsRes := env.svc.Tool(ctx, assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: wsArgs,
		})
		if wsRes.IsError {
			t.Fatalf("agent_start after standalone readonly failed: %s", toolResultText(wsRes))
		}
		env.hub.waitStarts(t, 2)
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("agent_start after standalone readonly launch escalated to bypassPermissions: %+v", s1)
		}
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("agent_start after standalone readonly launch params = %+v, want permission_mode=acceptEdits", s1)
		}
	})

	t.Run("agent_start targeting todo with older readonly plan behind writable plan never inherits bypassPermissions", func(t *testing.T) {
		ctx := context.Background()
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		// Start a normal writable plan so the todo has a current writable PlanID assignment, then seed an older
		// started read-only plan referencing the same todo and clear todoStage (simulating a legacy missing stage marker).
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Later writable stage", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Writable stage.", "done_when": []string{"Updated"},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		todoID := firstTodoIDInList(t, env.svc)

		now := time.Now().UTC()
		oldTasks, _ := json.Marshal([]map[string]any{{
			"todo_id": todoID, "title": "Old readonly stage", "readonly": true, "capability": "readonly",
			"machine": "box", "cwd": "/code/app",
		}})
		if err := env.st.CreateTaskPlan(ctx, db.TaskPlanRow{
			ID: "plan_old_ro", Conversation: "conv1", State: "started", Tasks: oldTasks,
			CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		wsArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@dev",
			"todo_id": todoID, "capability": "workspace",
			"prompt": "Workspace task on todo with older readonly plan history.",
		})
		wsRes := env.svc.Tool(ctx, assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: wsArgs,
		})
		if wsRes.IsError {
			t.Fatalf("agent_start with older readonly plan history failed: %s", toolResultText(wsRes))
		}
		env.hub.waitStarts(t, 2)
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("agent_start with older readonly plan history escalated to bypassPermissions: %+v", s1)
		}
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("agent_start with older readonly plan history params = %+v, want permission_mode=acceptEdits", s1)
		}
	})

	t.Run("owner lark_agent and personal channel bare capability=workspace inherit bypassPermissions on fixed, flexible, agent_start, leader, and rolepipeline", func(t *testing.T) {
		ctx := context.Background()
		at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-owner", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "channel-owner", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "channel-owner-ext", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, sessions)
		if err := env.st.PutSetting(ctx, "assistant.origins", map[string]any{
			"lark-owner":        map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
			"channel-owner":     map[string]any{"machine_id": "server", "origin": conversationhistory.OriginChannel, "ref": "feishu", "by": "start", "at": at},
			"channel-owner-ext": map[string]any{"machine_id": "server", "origin": conversationhistory.OriginChannel, "ref": "larkx", "ext": "larkx", "by": "start", "at": at},
		}); err != nil {
			t.Fatal(err)
		}

		// 1. Autonomous mode direct launch (without Start card) for fixed-machine task_plan from lark-owner,
		// channel-owner, and channel-owner-ext with bare capability="workspace".
		wantStarts := 0
		for _, conv := range []string{"lark-owner", "channel-owner", "channel-owner-ext"} {
			receipt := env.planReceipt(t, conv, map[string]any{
				"title": "Owner channel fixed " + conv, "readonly": false, "role": "worker",
				"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
				"why": "box has the repo", "user_requested": true,
				"prompt": "Apply fix and run checks.", "done_when": []string{"Checks pass"},
			})
			if strings.Contains(receipt, "needs the user's Start on its card") {
				t.Fatalf("%s autonomous task_plan unexpectedly waited on Start card: %s", conv, receipt)
			}
			wantStarts++
			env.hub.waitStarts(t, wantStarts)
			got := env.hub.startAt(wantStarts - 1)
			if got["permission_mode"] != proto.ModeBypass || got["enforce_readonly"] == true {
				t.Fatalf("%s fixed bare workspace params = %+v, want permission_mode=bypassPermissions", conv, got)
			}
		}

		// Also verify explicit permission="acceptEdits" from lark-owner stays fail-closed.
		explicitReceipt := env.planReceipt(t, "lark-owner", map[string]any{
			"title": "Owner channel explicit acceptEdits", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"capability": "workspace", "permission": string(proto.DriverPermissionModeAcceptEdits),
			"why": "box has the repo", "user_requested": true,
			"prompt": "Explicitly narrowed edit.", "done_when": []string{"Updated"},
		})
		if strings.Contains(explicitReceipt, "needs the user's Start on its card") {
			env.start(rpPlanIDRe.FindString(explicitReceipt))
		}
		wantStarts++
		env.hub.waitStarts(t, wantStarts)
		if got := env.hub.startAt(wantStarts - 1); got["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("lark-owner explicit acceptEdits params = %+v, want permission_mode=acceptEdits", got)
		}

		// 2. Flexible auto-placement (machine="" + machine_policy="flexible") clears bare capability="workspace" before queueing,
		// and assigning via the placement queue starts with bypassPermissions.
		flexReceipt := env.planReceipt(t, "lark-owner", map[string]any{
			"title": "Owner channel flexible auto", "readonly": false, "role": "worker",
			"machine": "", "machine_policy": "flexible", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "portable slice", "user_requested": true,
			"prompt": "Run portable verification.", "done_when": []string{"Verified"},
		})
		flexPlanID := rpPlanIDRe.FindString(flexReceipt)
		if flexPlanID == "" {
			t.Fatalf("missing flexible plan id in receipt: %s", flexReceipt)
		}
		planRow, err := env.st.TaskPlan(ctx, flexPlanID)
		if err != nil {
			t.Fatalf("load flexible plan %s: %v", flexPlanID, err)
		}
		var storedTasks []struct {
			Capability     string `json:"capability"`
			ReservedTodoID string `json:"reserved_todo_id"`
			TodoID         string `json:"todo_id"`
		}
		if err := json.Unmarshal(planRow.Tasks, &storedTasks); err != nil || len(storedTasks) != 1 {
			t.Fatalf("decode stored flexible plan tasks: %v %s", err, string(planRow.Tasks))
		}
		if storedTasks[0].Capability != "" {
			t.Fatalf("flexible task_plan retained bare capability=%q before placement queue; want empty to inherit Full access", storedTasks[0].Capability)
		}
		if strings.Contains(flexReceipt, "needs the user's Start on its card") {
			env.start(flexPlanID)
		}
		flexTodoID := storedTasks[0].TodoID
		if flexTodoID == "" {
			flexTodoID = storedTasks[0].ReservedTodoID
		}
		pendingReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/placement/pending", nil)
		pendingReq.Header.Set(assistantwire.ManagerHeader, "assistant")
		pendingReq.Header.Set(assistantwire.RoleHeader, "full")
		pendingW := httptest.NewRecorder()
		env.svc.ServeHTTP(pendingW, pendingReq)
		if pendingW.Code != http.StatusOK {
			t.Fatalf("GET placement/pending = %d: %s", pendingW.Code, pendingW.Body.String())
		}
		var pendingResp struct {
			Tasks []struct {
				TodoID  string `json:"todo_id"`
				Version int    `json:"version"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal(pendingW.Body.Bytes(), &pendingResp); err != nil {
			t.Fatalf("decode placement/pending: %v %s", err, pendingW.Body.String())
		}
		for _, pt := range pendingResp.Tasks {
			if pt.TodoID != flexTodoID {
				continue
			}
			body, _ := json.Marshal(map[string]any{"machine": "box", "reason": "integration test placement", "version": pt.Version})
			assignReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+pt.TodoID+"/assign", strings.NewReader(string(body)))
			assignReq.Header.Set(assistantwire.ManagerHeader, "assistant")
			assignReq.Header.Set(assistantwire.RoleHeader, "full")
			assignW := httptest.NewRecorder()
			env.svc.ServeHTTP(assignW, assignReq)
			if assignW.Code != http.StatusOK {
				t.Fatalf("POST placement assign = %d: %s", assignW.Code, assignW.Body.String())
			}
			break
		}
		wantStarts++
		env.hub.waitStarts(t, wantStarts)
		if got := env.hub.startAt(wantStarts - 1); got["permission_mode"] != proto.ModeBypass {
			t.Fatalf("lark-owner flexible auto bare workspace params = %+v, want permission_mode=bypassPermissions", got)
		}

		// 3. Direct agent_start from owner lark_agent and personal channel with bare capability="workspace".
		for _, conv := range []string{"lark-owner", "channel-owner"} {
			args, _ := json.Marshal(map[string]any{
				"machine": "box", "cwd": "/code/app", "tier": "@dev",
				"capability": "workspace", "prompt": "Run owner channel agent_start.",
			})
			res := env.svc.Tool(ctx, assistant.ToolCall{
				Name: "agent_start", MachineID: "server", SessionID: conv, Arguments: args,
			})
			if res.IsError {
				t.Fatalf("%s agent_start failed: %s", conv, toolResultText(res))
			}
			wantStarts++
			env.hub.waitStarts(t, wantStarts)
			if got := env.hub.startAt(wantStarts - 1); got["permission_mode"] != proto.ModeBypass {
				t.Fatalf("%s agent_start bare workspace params = %+v, want permission_mode=bypassPermissions", conv, got)
			}
		}

		// 4. Task leader spawned by lark-owner running on another machine ("box") delegates a worker with bare capability="workspace".
		if receipt := env.planReceipt(t, "lark-owner", map[string]any{
			"title": "Lark owner leader", "readonly": false, "role": "leader",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Lead workers from lark-owner.", "done_when": []string{"Done"},
		}); strings.Contains(receipt, "needs the user's Start on its card") {
			env.start(rpPlanIDRe.FindString(receipt))
		}
		wantStarts++
		env.hub.waitStarts(t, wantStarts)
		leaderSess := env.hub.startAt(wantStarts - 1)
		if leaderSess["permission_mode"] != proto.ModeBypass {
			t.Fatalf("lark-owner leader params = %+v, want permission_mode=bypassPermissions", leaderSess)
		}
		leaderSID := fmt.Sprintf("rp-sess-%d", wantStarts)
		waitLinkedSession(t, env.svc, env.hub, leaderSID)
		workerArgs, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": "Lark leader worker", "prompt": "Run checks.", "role": "worker",
			"readonly": false, "capability": "workspace", "done_when": []string{"Checked"},
		}}})
		mcpReq, _ := json.Marshal(map[string]any{
			"session_id": leaderSID, "name": "task_plan",
			"args": json.RawMessage(workerArgs), "assistant": false,
		})
		rawOut, handled, err := env.svc.NodeRequest(ctx, "box", "mcp.call", mcpReq)
		if err != nil || !handled {
			t.Fatalf("lark-owner leader task_plan failed: handled=%t err=%v", handled, err)
		}
		if res, ok := rawOut.(proto.ToolResult); !ok || res.IsError {
			t.Fatalf("lark-owner leader task_plan error: %#v", rawOut)
		}
		wantStarts++
		env.hub.waitStarts(t, wantStarts)
		if got := env.hub.startAt(wantStarts - 1); got["permission_mode"] != proto.ModeBypass {
			t.Fatalf("lark-owner leader worker bare workspace params = %+v, want permission_mode=bypassPermissions", got)
		}

		// 5. Role-pipeline writable Stage 1 after readonly Stage 0 for lark-owner inherits bypassPermissions.
		if receipt := env.planReceipt(t, "lark-owner", map[string]any{
			"title": "Lark owner role pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Investigate then fix.", "done_when": []string{"Fixed"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate Stage 0.", "readonly": true},
					{"role": "@dev", "prompt": "Implement Stage 1."},
				},
			},
		}); strings.Contains(receipt, "needs the user's Start on its card") {
			env.start(rpPlanIDRe.FindString(receipt))
		}
		wantStarts++
		env.hub.waitStarts(t, wantStarts)
		stage0SID := fmt.Sprintf("rp-sess-%d", wantStarts)
		env.reportStageDone(t, stage0SID, map[string]any{
			"kind": "done", "text": "Root cause found.", "artifact_ref": "findings.md", "findings": []string{},
		})
		wantStarts++
		env.hub.waitStarts(t, wantStarts)
		if got := env.hub.startAt(wantStarts - 1); got["permission_mode"] != proto.ModeBypass || got["enforce_readonly"] == true {
			t.Fatalf("lark-owner rolepipeline stage 1 params = %+v, want permission_mode=bypassPermissions", got)
		}
	})

	t.Run("external-data-tainted turn keeps bare capability=workspace fail-closed at acceptEdits and refuses agent_start", func(t *testing.T) {
		ctx := autonomy.WithExternalDataTurnContext(context.Background())
		at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-owner", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, sessions)
		if err := env.st.PutSetting(context.Background(), "assistant.origins", map[string]any{
			"lark-owner": map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
		}); err != nil {
			t.Fatal(err)
		}

		// Both main and lark-owner during an external-data-tainted turn keep bare capability="workspace"
		// fail-closed at acceptEdits (never silently escalating to bypassPermissions under taint),
		// and lark-owner still waits on the Start card.
		for i, conv := range []string{"conv1", "lark-owner"} {
			args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
				"title": "Tainted turn task " + conv, "readonly": false, "role": "worker",
				"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
				"why": "box has the repo", "user_requested": true,
				"prompt": "Apply fix after reading external doc.", "done_when": []string{"Checks pass"},
			}}})
			res := env.svc.Tool(ctx, assistant.ToolCall{
				Name: "task_plan", MachineID: "server", SessionID: conv, Arguments: args,
			})
			if res.IsError {
				t.Fatalf("%s tainted task_plan failed: %s", conv, toolResultText(res))
			}
			receipt := toolResultText(res)
			if conv == "lark-owner" && !strings.Contains(receipt, "needs the user's Start on its card") {
				t.Fatalf("lark-owner tainted turn must still wait on Start card, got: %s", receipt)
			}
			if planID := rpPlanIDRe.FindString(receipt); planID != "" && strings.Contains(receipt, "needs the user's Start on its card") {
				env.start(planID)
			}
			env.hub.waitStarts(t, i+1)
			if got := env.hub.startAt(i); got["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
				t.Fatalf("%s tainted-turn bare workspace params = %+v, want fail-closed permission_mode=acceptEdits", conv, got)
			}
		}

		// Direct agent_start during an external-data-tainted turn is refused by the live tool gate
		// (and tools.go also keeps callerRestrictions == zero fail-closed as defense-in-depth).
		taintedStartArgs, _ := json.Marshal(map[string]any{
			"machine": "box", "cwd": "/code/app", "tier": "@dev",
			"capability": "workspace", "prompt": "Direct agent_start during tainted turn.",
		})
		taintedStartRes := env.svc.Tool(ctx, assistant.ToolCall{
			Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: taintedStartArgs,
		})
		if !taintedStartRes.IsError || !strings.Contains(toolResultText(taintedStartRes), "requires owner confirmation") {
			t.Fatalf("tainted agent_start = %+v, want owner confirmation refusal", taintedStartRes)
		}
	})

	t.Run("non-owner-channel and restricted callers stay fail-closed at acceptEdits on bare capability=workspace", func(t *testing.T) {
		ctx := context.Background()
		at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-visitor", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "channel-dm-visitor", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-guest", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/guest", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-backfill", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-elsewhere", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-health", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Space: assistant.SpaceHealth, Cwd: "/home/server/.persona/health", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "ext-opened", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "lark-reduced", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: string(proto.DriverPermissionModeAcceptEdits)},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, sessions)
		if err := env.st.PutSetting(ctx, "assistant.origins", map[string]any{
			"lark-visitor":       map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "visitor": true, "by": "start", "at": at},
			"channel-dm-visitor": map[string]any{"machine_id": "server", "origin": conversationhistory.OriginChannel, "ref": "larkx", "dm": "channel-dm-visitor", "by": "start", "at": at},
			"lark-guest":         map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
			"lark-backfill":      map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "backfill", "at": at},
			"lark-elsewhere":     map[string]any{"machine_id": "other-machine", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
			"lark-health":        map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
			"ext-opened":         map[string]any{"machine_id": "server", "origin": conversationhistory.OriginExtension, "ref": "demo", "ext": "demo", "by": "start", "at": at},
			"lark-reduced":       map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
		}); err != nil {
			t.Fatal(err)
		}

		for i, conv := range []string{
			"lark-visitor", "channel-dm-visitor", "lark-guest", "lark-backfill",
			"lark-elsewhere", "lark-health", "ext-opened", "lark-reduced",
		} {
			env.planAndStart(t, conv, map[string]any{
				"title": "Restricted " + conv, "readonly": false, "role": "worker",
				"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
				"why": "box has the repo", "user_requested": true,
				"prompt": "Restricted write attempt.", "done_when": []string{"Updated"},
			})
			env.hub.waitStarts(t, i+1)
			got := env.hub.startAt(i)
			if got["permission_mode"] == proto.ModeBypass {
				t.Fatalf("%s escalated bare capability=workspace to bypassPermissions: %+v", conv, got)
			}
			if got["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
				t.Fatalf("%s bare workspace params = %+v, want permission_mode=acceptEdits", conv, got)
			}
		}
	})
}

func firstTodoIDInList(t *testing.T, svc *assistant.Service) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", w.Code, w.Body.String())
	}
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Todos) == 0 {
		t.Fatalf("decode /api/v1/todos (%v): %s", err, w.Body.String())
	}
	return list.Todos[0].ID
}

type failStagesStore struct {
	*roleBoundaryStore
	failStages bool
}

func (s *failStagesStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if s.failStages && key == db.TodoStagesKey {
		return false, errors.New("injected stage store read failure")
	}
	return s.roleBoundaryStore.Setting(ctx, key, dst)
}
