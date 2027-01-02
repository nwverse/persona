//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func agentModesRig(t *testing.T) *fleetTest { t.Helper(); ft, _ := switchRig(t); return ft }

func runAgentModes(t *testing.T, ft *fleetTest, conv string, args map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return ft.s.runTool(context.Background(), "server", conv, "agent_modes", raw)
}

func runningAgentSession(sid string) proto.Session {
	return proto.Session{
		SessionID: sid, MachineID: "mac", Cwd: "/code/app", Agent: "claude", Launcher: "claude",
		PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(), StartedByPersona: true,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Modes: proto.CanModes(true), Model: proto.Bool(true)},
	}
}

func TestAgentModesModelAndEffort(t *testing.T) {
	t.Run("updates model and effort without permission card", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.sessions("mac", runningAgentSession("s1abcdef01"))
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "changed": true}, nil }}
		if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "model": "opus", "effort": "high"}); err != nil {
			t.Fatalf("agent_modes: %v", err)
		}
		if qs := ft.s.pendingQuestions(); len(qs) != 0 {
			t.Fatalf("unexpected confirmation cards: %+v", qs)
		}
		calls := nodeCalls(ft.f)
		if len(calls) != 1 || calls[0].Method != DeviceSessionModes {
			t.Fatalf("calls: %+v", calls)
		}
		p := callParams(t, calls[0])
		if p["session_id"] != "s1abcdef01" || p["model"] != "opus" || p["effort"] != "high" {
			t.Fatalf("params = %v", p)
		}
		if _, hasPerm := p["permission_mode"]; hasPerm {
			t.Fatalf("unexpected permission_mode in params: %v", p)
		}
		if _, hasLauncher := p["launcher"]; hasLauncher {
			t.Fatalf("unexpected launcher in params: %v", p)
		}
	})
	t.Run("reports unchanged and queued effort outcomes faithfully", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.sessions("mac", runningAgentSession("s1abcdef01"))
		for _, tc := range []struct {
			reply map[string]any
			args  map[string]any
			key   string
			want  string
		}{
			{map[string]any{"ok": true, "changed": false}, map[string]any{"machine": "mac", "session_id": "s1abcdef", "model": "sonnet"}, "model", "sonnet"},
			{map[string]any{"ok": true, "changed": true, "pending_effort": "max"}, map[string]any{"machine": "mac", "session_id": "s1abcdef", "effort": "max"}, "effort", "max"},
		} {
			ft.f.calls = nil
			ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return tc.reply, nil }}
			if _, err := runAgentModes(t, ft, "conv1", tc.args); err != nil {
				t.Fatalf("agent_modes %s: %v", tc.key, err)
			}
			if calls := nodeCalls(ft.f); len(calls) != 1 || calls[0].Method != DeviceSessionModes || callParams(t, calls[0])[tc.key] != tc.want {
				t.Fatalf("calls = %+v", calls)
			}
		}
	})
	t.Run("local nodeCall attaches AssistantModeActor for audit trail", func(t *testing.T) {
		ft := newFleetTestNoStore(t)
		d := &modeActorDevices{}
		ft.s.devs = &devicesOver{Devices: &fakeDevices{}, callNode: d.callNode}
		if err := ft.s.nodeCall(context.Background(), "box", DeviceSessionModes, map[string]any{"session_id": "s1abcdef01", "permission_mode": "plan"}, nil); err != nil {
			t.Fatal(err)
		}
		if len(d.actors) != 1 || d.actors[0] == nil || d.actors[0].Kind != "assistant" {
			t.Fatalf("actors = %+v, want assistant", d.actors)
		}
	})
}

func TestAgentModesNoOpDeduplication(t *testing.T) {
	ft := agentModesRig(t)
	s := runningAgentSession("s1abcdef01")
	s.PermissionMode = "plan"
	ft.sessions("mac", s)
	if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "permission_mode": "plan"}); err != nil {
		t.Fatalf("noop: %v", err)
	}
	if len(nodeCalls(ft.f)) != 0 || len(ft.s.pendingQuestions()) != 0 {
		t.Fatalf("noop triggered RPC or card: calls=%+v", nodeCalls(ft.f))
	}
	ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "changed": true}, nil }}
	if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "model": "opus", "permission_mode": "plan"}); err != nil {
		t.Fatalf("mixed noop perm: %v", err)
	}
	calls := nodeCalls(ft.f)
	if len(calls) != 1 || callParams(t, calls[0])["model"] != "opus" {
		t.Fatalf("calls = %+v", calls)
	}
	if _, hasPerm := callParams(t, calls[0])["permission_mode"]; hasPerm {
		t.Fatalf("redundant permission_mode was sent: %v", callParams(t, calls[0]))
	}
}

func TestAgentModesStrictInputValidation(t *testing.T) {
	ft := agentModesRig(t)
	ft.sessions("mac", runningAgentSession("s1abcdef01"))
	for _, raw := range []string{`{"machine":"mac","session_id":"s1abcdef"}`, `{"machine":"mac","session_id":"s1abcdef","effort":"turbo"}`} {
		if _, err := ft.s.runTool(context.Background(), "server", "conv1", "agent_modes", json.RawMessage(raw)); err == nil {
			t.Fatalf("expected validation error for %s", raw)
		}
	}
	if len(nodeCalls(ft.f)) != 0 {
		t.Fatalf("invalid inputs called node: %+v", nodeCalls(ft.f))
	}
}

func TestAgentModesTargetAndSafetyRefusals(t *testing.T) {
	t.Run("assistant, stopped, external, safety-refused, and capability refusals", func(t *testing.T) {
		ft := agentModesRig(t)
		macDev, _ := ft.s.fleetMachineByID("mac", false)
		asst := runningAgentSession("a1abcdef01")
		asst.Cwd, asst.Assistant = macDev.AssistantCwd(), true
		stopped := runningAgentSession("s2abcdef01")
		stopped.Agent, stopped.Status = "codex", proto.StatusOffline
		ext := runningAgentSession("s3abcdef01")
		ext.SourceKind, ext.StartedByPersona = proto.SourceRuntime, false
		safety := runningAgentSession("s4abcdef01")
		safety.ModelFallback = &proto.ModelRefusal{Category: proto.ModelRecoveryReasonSafeguards, Explanation: "safety policy blocked"}
		safety.TurnError = "API Error: 503 Service Unavailable"
		noModes := runningAgentSession("s5abcdef01")
		noModes.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Modes: proto.CanModes(false), Model: proto.Bool(false)}
		noModes.ReadOnlyReason = "desktop app"
		paseo := runningAgentSession("s6abcdef01")
		paseo.Agent, paseo.Efforts = "codex", []string{"low", "high"}
		paseo.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Modes: proto.CanModes(false), Model: proto.Bool(true), PermissionModes: proto.PermissionModeSetOf("default", proto.ModeBypass)}
		legacy := proto.Session{SessionID: "s7abcdef01", MachineID: "mac", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()}
		ft.sessions("mac", asst, stopped, ext, safety, noModes, paseo, legacy)
		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"assistant conversation", map[string]any{"machine": "mac", "session_id": asst.SessionID, "model": "opus"}},
			{"stopped session", map[string]any{"machine": "mac", "session_id": stopped.SessionID, "model": "opus"}},
			{"unmanaged external runtime", map[string]any{"machine": "mac", "session_id": ext.SessionID, "model": "opus"}},
			{"modes=false forbids permission_mode", map[string]any{"machine": "mac", "session_id": noModes.SessionID, "permission_mode": "plan"}},
			{"model=false forbids model", map[string]any{"machine": "mac", "session_id": noModes.SessionID, "model": "opus"}},
			{"modes=false no efforts forbids effort", map[string]any{"machine": "mac", "session_id": noModes.SessionID, "effort": "high"}},
			{"PermissionModes set rejects unsupported mode", map[string]any{"machine": "mac", "session_id": paseo.SessionID, "permission_mode": "plan"}},
			{"Efforts list rejects unsupported effort", map[string]any{"machine": "mac", "session_id": paseo.SessionID, "effort": "xhigh"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := runAgentModes(t, ft, "conv1", tc.args); err == nil {
					t.Fatalf("expected refusal for %s", tc.name)
				}
			})
		}
		if len(nodeCalls(ft.f)) != 0 {
			t.Fatalf("refused cases called node: %+v", nodeCalls(ft.f))
		}
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "changed": true}, nil }}
		if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": safety.SessionID, "model": "opus"}); err != nil {
			t.Fatalf("safety refusal model change: %v", err)
		}
		if calls := nodeCalls(ft.f); len(calls) != 1 || callParams(t, calls[0])["session_id"] != safety.SessionID || callParams(t, calls[0])["model"] != "opus" {
			t.Fatalf("safety refusal calls = %+v", calls)
		}
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: proto.CodeModesOnComputer, Message: "change modes on the computer"}
		}}
		_, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": legacy.SessionID, "model": "opus"})
		var re *rpc.Error
		if err == nil || !errors.As(err, &re) || re.Code != proto.CodeModesOnComputer {
			t.Fatalf("legacy refusal = %v, want rpc code %s", err, proto.CodeModesOnComputer)
		}
	})
	t.Run("read-only task blocks permission_mode but allows model and effort", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.sessions("mac", runningAgentSession("s1abcdef01"))
		todo := todobook.Todo{ID: "todo_ro_1", Origin: "conv1", Title: "Inspect code", CreatedAt: time.Now()}
		seedTodoMap(ft.s, map[string]*todobook.Todo{todo.ID: &todo})
		if err := ft.s.linkTodoAgentWithSource(context.Background(), todo.ID, "mac", "s1abcdef01", "", "", "", "", "manual", ""); err != nil {
			t.Fatal(err)
		}
		mustSaveTestPlan(t, ft.s, &TaskPlan{ID: "plan_ro", Conversation: "conv1", State: planStarted, Tasks: []PlanTask{{TodoID: todo.ID, Readonly: true}}})
		if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "permission_mode": "acceptEdits"}); err == nil {
			t.Fatal("expected read-only task permission_mode refusal")
		}
		if len(nodeCalls(ft.f)) != 0 || len(ft.s.pendingQuestions()) != 0 {
			t.Fatalf("readonly refusal triggered RPC or card")
		}
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "changed": true}, nil }}
		if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "effort": "high"}); err != nil {
			t.Fatalf("readonly effort: %v", err)
		}
		if calls := nodeCalls(ft.f); len(calls) != 1 || callParams(t, calls[0])["effort"] != "high" {
			t.Fatalf("readonly effort calls = %+v", calls)
		}
		if err := ft.s.patchPlanTask(t.Context(), "plan_ro", 0, func(pt *PlanTask) {
			pt.Resolved = &assistantwire.ResolvedLaunchWire{Capability: "readonly", Runtime: "claude", ReadonlyMode: "prompt"}
		}); err != nil {
			t.Fatal(err)
		}
		if readonly, err := ft.s.isReadonlyTaskSession(context.Background(), "mac", "s1abcdef01"); err != nil || !readonly {
			t.Errorf("read-only task must stay read-only to agent_modes: readonly=%v err=%v", readonly, err)
		}
	})
	t.Run("unresolved approval blocks permission_mode but allows model", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.sessions("mac", runningAgentSession("s1abcdef01"))
		pendCard(ft.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_wait", MachineID: "mac", SessionID: "s1abcdef01", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}})
		if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "permission_mode": proto.ModeBypass}); err == nil {
			t.Fatal("expected unresolved approval refusal")
		}
		if len(nodeCalls(ft.f)) != 0 {
			t.Fatalf("node called while approval unresolved")
		}
	})
}
