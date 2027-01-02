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

type agentModesOut struct {
	res string
	err error
}

func startAgentModes(t *testing.T, ft *fleetTest, conv string, args map[string]any) <-chan agentModesOut {
	t.Helper()
	done := make(chan agentModesOut, 1)
	go func() { res, err := runAgentModes(t, ft, conv, args); done <- agentModesOut{res, err} }()
	return done
}

func waitAgentModesCard(t *testing.T, s *Service) proto.Interaction {
	t.Helper()
	ticker, deadline := time.NewTicker(5*time.Millisecond), time.After(5*time.Second)
	defer ticker.Stop()
	for {
		if qs := s.pendingQuestions(); len(qs) == 1 {
			return qs[0]
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for agent_modes confirmation card")
		case <-ticker.C:
		}
	}
}

func answerAgentModesCard(t *testing.T, s *Service, id string, res proto.Resolution) {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: id, Answer: raw}); err != nil {
		t.Fatalf("answer card %s: %v", id, err)
	}
}

func runningAgentSession(sid string) proto.Session {
	return proto.Session{
		SessionID: sid, MachineID: "mac", Cwd: "/code/app", Agent: "claude", Launcher: "claude",
		PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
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

func TestAgentModesPermissionConfirmation(t *testing.T) {
	t.Run("requires owner approval card and applies restart outcome", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.f.hello.Locale = "en"
		ft.sessions("mac", runningAgentSession("s1abcdef01"))
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "changed": true, "applied": "restart"}, nil
		}}
		done := startAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "permission_mode": proto.ModeBypass, "effort": "high"})
		ix := waitAgentModesCard(t, ft.s)
		if !ix.OwnerProposal || ix.ToolName != "agent_modes" || ix.Kind != proto.IxPermission {
			t.Fatalf("card = %+v, want OwnerProposal agent_modes IxPermission", ix)
		}
		if !strings.Contains(ix.Summary, "permission_mode=default→bypassPermissions") || !strings.Contains(ix.Summary, "permission prompts") {
			t.Fatalf("bypass card summary missing details: %q", ix.Summary)
		}
		var input map[string]string
		if err := json.Unmarshal(ix.ToolInput, &input); err != nil {
			t.Fatal(err)
		}
		if input["machine"] != "mac" || input["session_id"] != "s1abcdef01" || input["from_permission_mode"] != "default" || input["permission_mode"] != proto.ModeBypass {
			t.Fatalf("canonical tool input = %v", input)
		}
		allow := true
		answerAgentModesCard(t, ft.s, ix.ID, proto.Resolution{Allow: &allow})
		if out := <-done; out.err != nil {
			t.Fatalf("agent_modes error: %v", out.err)
		}
		calls := nodeCalls(ft.f)
		if len(calls) != 1 || calls[0].Method != DeviceSessionModes {
			t.Fatalf("calls = %+v", calls)
		}
		if p := callParams(t, calls[0]); p["permission_mode"] != proto.ModeBypass || p["effort"] != "high" {
			t.Fatalf("params = %v", p)
		}
	})
	t.Run("rejects assistant self-approval of permission card", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.sessions("mac", runningAgentSession("s1abcdef01"))
		done := startAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "permission_mode": "acceptEdits"})
		ix := waitAgentModesCard(t, ft.s)
		allow := true
		answerAgentModesCard(t, ft.s, ix.ID, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant})
		if out := <-done; out.err != nil || len(nodeCalls(ft.f)) != 0 {
			t.Fatalf("assistant self-approval bypassed owner gate: res=%q err=%v calls=%+v", out.res, out.err, nodeCalls(ft.f))
		}
	})
	t.Run("owner decline calls no node RPC", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.sessions("mac", runningAgentSession("s1abcdef01"))
		done := startAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "permission_mode": "plan"})
		ix := waitAgentModesCard(t, ft.s)
		deny := false
		answerAgentModesCard(t, ft.s, ix.ID, proto.Resolution{Allow: &deny})
		if out := <-done; out.err != nil || len(nodeCalls(ft.f)) != 0 {
			t.Fatalf("declined = %q, err = %v, calls = %+v", out.res, out.err, nodeCalls(ft.f))
		}
	})
	t.Run("stopped Claude terminal saves for next start and requires owner phone approval for bypass", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.f.hello.Locale = "en"
		stopped := runningAgentSession("s8abcdef01")
		stopped.Status, stopped.State = proto.StatusOffline, proto.StateOffline
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true}
		ft.sessions("mac", stopped)
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "changed": true, "applied": "resume"}, nil
		}}
		if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s8abcdef", "model": "opus", "effort": "high"}); err != nil {
			t.Fatalf("stopped model/effort: %v", err)
		}
		if calls := nodeCalls(ft.f); len(calls) != 1 || callParams(t, calls[0])["model"] != "opus" || callParams(t, calls[0])["effort"] != "high" {
			t.Fatalf("stopped model/effort calls = %+v", calls)
		}
		for _, tc := range []struct {
			mode  string
			allow bool
		}{{proto.ModeBypass, true}, {"plan", false}} {
			callsBefore := len(nodeCalls(ft.f))
			done := startAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s8abcdef", "permission_mode": tc.mode})
			ix := waitAgentModesCard(t, ft.s)
			if !ix.OwnerProposal || ix.ToolName != "agent_modes" || ix.Kind != proto.IxPermission {
				t.Fatalf("card = %+v", ix)
			}
			allow := tc.allow
			answerAgentModesCard(t, ft.s, ix.ID, proto.Resolution{Allow: &allow})
			if out := <-done; out.err != nil {
				t.Fatalf("stopped %s allow=%v: %v", tc.mode, tc.allow, out.err)
			}
			wantCalls := callsBefore
			if tc.allow {
				wantCalls++
			}
			if got := len(nodeCalls(ft.f)); got != wantCalls {
				t.Fatalf("stopped %s allow=%v calls = %d, want %d", tc.mode, tc.allow, got, wantCalls)
			}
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

func TestAgentSendPerTurnEffort(t *testing.T) {
	ft := agentModesRig(t)
	setSettings(t, ft.s, func(v *Settings) { v.Main, v.MachineID = "conv1", "server" })
	s1 := runningAgentSession("s1abcdef01")
	s1.Effort, s1.Efforts = "high", []string{"low", "high", "max"}
	ft.sessions("mac", s1)
	res, err := ft.s.runTool(context.Background(), "server", "conv1", "agent_send", json.RawMessage(`{"machine":"mac","session_id":"s1abcdef01","effort":"low","text":"rebase and check diff"}`))
	if err != nil || !strings.Contains(res, "Effort set to low.") {
		t.Fatalf("agent_send effort=low = (%q, %v)", res, err)
	}
	calls := nodeCalls(ft.f)
	if len(calls) != 2 || calls[0].Method != DeviceSessionModes || calls[1].Method != DeviceSessionSend || callParams(t, calls[0])["effort"] != "low" || callParams(t, calls[0])["queue_effort"] != true || callParams(t, calls[1])["steer"] != nil || callParams(t, calls[1])["wait_for_effort"] != true {
		t.Fatalf("expected session.modes(low,queue_effort) then wait_for_effort session.send, got %+v", calls)
	}
	if _, err = ft.s.runTool(context.Background(), "server", "side-conv", "agent_send", json.RawMessage(`{"machine":"mac","session_id":"s1abcdef01","effort":"low","text":"hi"}`)); err == nil || !strings.Contains(err.Error(), "custody") {
		t.Fatalf("unrelated side conv effort err = %v, want custody refusal", err)
	}
	ft.f.calls = nil
	if res, err = ft.s.runTool(context.Background(), "server", "conv1", "agent_send", json.RawMessage(`{"machine":"mac","session_id":"s1abcdef01","effort":"high","text":"continue"}`)); err != nil || strings.Contains(res, "Effort") {
		t.Fatalf("same-effort send = (%q, %v)", res, err)
	}
	if calls = nodeCalls(ft.f); len(calls) != 1 || calls[0].Method != DeviceSessionSend {
		t.Fatalf("expected only session.send on matching effort, got %+v", calls)
	}
	ft.f.calls = nil
	if _, err = ft.s.runTool(context.Background(), "server", "conv1", "agent_send", json.RawMessage(`{"machine":"mac","session_id":"s1abcdef01","effort":"xhigh","text":"no"}`)); err == nil || !strings.Contains(err.Error(), "supported: low, high, max") {
		t.Fatalf("unsupported effort err = %v", err)
	}
	ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return nil, errors.New("rejected") }}
	if _, err = ft.s.runTool(context.Background(), "server", "conv1", "agent_send", json.RawMessage(`{"machine":"mac","session_id":"s1abcdef01","effort":"max","text":"plan"}`)); err == nil || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatalf("failed modes err = %v", err)
	}
	for _, call := range nodeCalls(ft.f) {
		if call.Method == DeviceSessionSend {
			t.Fatalf("session.send ran after failed session.modes: %+v", nodeCalls(ft.f))
		}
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

func TestAgentModesPrivacySpaceAndTOCTOU(t *testing.T) {
	t.Run("enforces privacy space isolation and isolated-space confirmation", func(t *testing.T) {
		ft := agentModesRig(t)
		ft.f.hello.Assistant.MachineID = "server"
		ft.d.add("server", "Server")
		ft.sessions("server", proto.Session{SessionID: "health-chat", MachineID: "server", Cwd: "/home/me/.persona/health", Assistant: true, Space: SpaceHealth, Status: proto.StatusIdle, UpdatedAt: time.Now()})
		healthAgent := runningAgentSession("h1abcdef01")
		healthAgent.Space = SpaceHealth
		defaultAgent := runningAgentSession("d1abcdef01")
		ft.sessions("mac", healthAgent, defaultAgent)
		if _, err := runAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": healthAgent.SessionID, "model": "opus"}); err == nil {
			t.Fatal("expected cross-space lookup refusal (default->health)")
		}
		if _, err := runAgentModes(t, ft, "health-chat", map[string]any{"machine": "mac", "session_id": defaultAgent.SessionID, "model": "opus"}); err == nil {
			t.Fatal("expected cross-space lookup refusal (health->default)")
		}
		if len(nodeCalls(ft.f)) != 0 {
			t.Fatalf("cross-space refusal called node: %+v", nodeCalls(ft.f))
		}
		ft.f.nodes = map[string]nodeAnswer{DeviceSessionModes: func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "changed": true}, nil }}
		done := startAgentModes(t, ft, "health-chat", map[string]any{"machine": "mac", "session_id": healthAgent.SessionID, "model": "opus"})
		ix := waitAgentModesCard(t, ft.s)
		if !ix.OwnerProposal || ix.ToolName != "agent_modes" {
			t.Fatalf("health outbound card = %+v", ix)
		}
		allow := true
		answerAgentModesCard(t, ft.s, ix.ID, proto.Resolution{Allow: &allow})
		if out := <-done; out.err != nil {
			t.Fatalf("health model change: %v", out.err)
		}
		if calls := nodeCalls(ft.f); len(calls) != 1 || callParams(t, calls[0])["session_id"] != healthAgent.SessionID || callParams(t, calls[0])["model"] != "opus" {
			t.Fatalf("health model change calls = %+v", calls)
		}
	})
	t.Run("rechecks target after confirmation wait (TOCTOU)", func(t *testing.T) {
		ft := agentModesRig(t)
		s := runningAgentSession("s1abcdef01")
		ft.sessions("mac", s)
		done := startAgentModes(t, ft, "conv1", map[string]any{"machine": "mac", "session_id": "s1abcdef", "permission_mode": "acceptEdits"})
		ix := waitAgentModesCard(t, ft.s)
		stopped := s
		stopped.Agent, stopped.Status = "codex", proto.StatusOffline
		ft.sessions("mac", stopped)
		allow := true
		answerAgentModesCard(t, ft.s, ix.ID, proto.Resolution{Allow: &allow})
		if out := <-done; out.err == nil || len(nodeCalls(ft.f)) != 0 {
			t.Fatalf("TOCTOU stopped err = %v, calls = %+v", out.err, nodeCalls(ft.f))
		}
	})
}
