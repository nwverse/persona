package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type modesIntegCall struct {
	Method string
	Params map[string]any
}

type modesIntegHub struct {
	*permTestHub
	mu            sync.Mutex
	recordedCalls []modesIntegCall
	modesAnswer   func(string, json.RawMessage) (any, error)
	screenFail    bool
	cardCh        chan proto.Interaction
}

func newModesIntegHub() *modesIntegHub {
	h := &modesIntegHub{permTestHub: newPermTestHub(), cardCh: make(chan proto.Interaction, 64)}
	h.devices = append(h.devices, assistant.Device{
		ID: "mac", Name: "Mac", Home: "/home/me", Online: true, Reachable: true,
	})
	return h
}

// Tell captures the service's fleet-interaction announcements (owner cards) deterministically, without requiring
// the hub Snapshot loop that Service.Run starts.
func (h *modesIntegHub) Tell(event string, params any) error {
	if event == w.EventFleetInteraction {
		if fi, ok := params.(w.FleetInteraction); ok {
			select {
			case h.cardCh <- fi.Interaction:
			default:
			}
		}
	}
	return h.permTestHub.Tell(event, params)
}

func (h *modesIntegHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == w.DeviceSessionModes || p.Method == w.DeviceSessionSend || p.Method == w.DeviceSessionSendOnce {
		var params map[string]any
		_ = json.Unmarshal(p.Params, &params)
		h.mu.Lock()
		h.recordedCalls = append(h.recordedCalls, modesIntegCall{Method: p.Method, Params: params})
		answer := h.modesAnswer
		h.mu.Unlock()

		if p.Method == w.DeviceSessionModes {
			if answer != nil {
				out, err := answer(p.Device, p.Params)
				if err != nil {
					return nil, err
				}
				raw, err := json.Marshal(out)
				if err != nil {
					return nil, err
				}
				return raw, nil
			}
			return json.RawMessage(`{}`), nil
		}
	}
	if p.Method == "session.screen" {
		h.mu.Lock()
		fail := h.screenFail
		h.mu.Unlock()
		if fail {
			return nil, errors.New("no screen")
		}
	}
	return h.permTestHub.DeviceCall(ctx, p)
}

func (h *modesIntegHub) setModesAnswer(answer func(string, json.RawMessage) (any, error)) {
	h.mu.Lock()
	h.modesAnswer = answer
	h.mu.Unlock()
}

func (h *modesIntegHub) setScreenFail(fail bool) {
	h.mu.Lock()
	h.screenFail = fail
	h.mu.Unlock()
}

func (h *modesIntegHub) calls() []modesIntegCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]modesIntegCall(nil), h.recordedCalls...)
}

type modesIntegDevices struct {
	*devices.Devices
	hub *modesIntegHub
}

func (d *modesIntegDevices) Summary(id string) (devices.Summary, bool) {
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	for _, dev := range d.hub.devices {
		if dev.ID == id {
			return devices.Summary{
				ID: dev.ID, Name: dev.Name, Home: dev.Home,
				Online: dev.Online, Reachable: dev.Reachable,
			}, true
		}
	}
	return devices.Summary{}, false
}

func (d *modesIntegDevices) List() []devices.Summary {
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	out := make([]devices.Summary, 0, len(d.hub.devices))
	for _, dev := range d.hub.devices {
		out = append(out, devices.Summary{
			ID: dev.ID, Name: dev.Name, Home: dev.Home,
			Online: dev.Online, Reachable: dev.Reachable,
		})
	}
	return out
}

func (d *modesIntegDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	return append([]proto.Session(nil), d.hub.sessions[id]...), true
}

func (d *modesIntegDevices) AtomicSessionsSnapshotState(dst []proto.Session, id string) ([]proto.Session, bool, bool, bool) {
	rows, _ := d.Sessions(id)
	return append(dst, rows...), true, true, true
}

func (d *modesIntegDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: true}, true
}

func (d *modesIntegDevices) Session(machine, id string) (proto.Session, bool) {
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	return sessionIn(d.hub.sessions[machine], true, id)
}

func modesIntegService(t *testing.T, hub *modesIntegHub, originSettings map[string]any) (*assistant.Service, *db.DB) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "conv1",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	if originSettings != nil {
		if err := database.PutSetting(ctx, origins.Key, originSettings); err != nil {
			t.Fatal(err)
		}
	}
	store := repositorystore.New(database)
	devs := &modesIntegDevices{Devices: devices.New(devices.Options{}), hub: hub}
	svc := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Devices: devs,
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	return svc, database
}

func modesIntegSetSessions(t *testing.T, svc *assistant.Service, hub *modesIntegHub, machine string, rows ...proto.Session) {
	t.Helper()
	hub.setSessions(machine, rows...)
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: machine, Sessions: rows})
}

func modesIntegCallerSession(t *testing.T, svc *assistant.Service, hub *modesIntegHub, mode string) {
	t.Helper()
	modesIntegSetSessions(t, svc, hub, "server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Agent: "persona",
		PermissionMode: mode, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC(),
	})
}

func modesIntegAgentSession(sid string) proto.Session {
	return proto.Session{
		SessionID: sid, MachineID: "mac", Cwd: "/code/app", Agent: "claude", Launcher: "claude",
		PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle,
		UpdatedAt: time.Now().UTC(), StartedByPersona: true,
		Capabilities: &proto.SessionCapabilities{
			Read: true, Send: true, Modes: proto.CanModes(true), Model: proto.Bool(true),
		},
	}
}

type modesIntegResult struct {
	text string
	err  error
}

func modesIntegRun(t *testing.T, svc *assistant.Service, conv string, args map[string]any) (string, error) {
	t.Helper()
	return runToolJSON(t, svc, conv, "agent_modes", args)
}

func modesIntegStart(t *testing.T, svc *assistant.Service, conv string, args map[string]any) <-chan modesIntegResult {
	t.Helper()
	done := make(chan modesIntegResult, 1)
	go func() {
		text, err := modesIntegRun(t, svc, conv, args)
		done <- modesIntegResult{text: text, err: err}
	}()
	return done
}

func modesIntegWaitCard(t *testing.T, hub *modesIntegHub) proto.Interaction {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case ix := <-hub.cardCh:
			if ix.ToolName == "agent_modes" || ix.Kind == proto.IxPermission {
				return ix
			}
		case <-time.After(time.Until(deadline)):
			t.Fatal("timed out waiting for agent_modes confirmation card")
		}
	}
}

func modesIntegAnswer(t *testing.T, svc *assistant.Service, id string, resolution proto.Resolution) {
	t.Helper()
	raw, err := json.Marshal(resolution)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Action(context.Background(), assistant.Action{
		Op: "answer", InteractionID: id, Answer: raw,
	}); err != nil {
		t.Fatalf("answer card %s: %v", id, err)
	}
}

func modesIntegRequireNoCard(t *testing.T, hub *modesIntegHub) {
	t.Helper()
	select {
	case ix := <-hub.cardCh:
		t.Fatalf("unexpected confirmation card: %+v", ix)
	default:
	}
}

func modesIntegSendCalls(hub *modesIntegHub) []modesIntegCall {
	var out []modesIntegCall
	for _, call := range hub.calls() {
		if call.Method == w.DeviceSessionSend || call.Method == w.DeviceSessionSendOnce {
			out = append(out, call)
		}
	}
	return out
}

func TestAgentModesPermissionConfirmation(t *testing.T) {
	t.Run("requires owner approval card above the supervisor ceiling and applies restart outcome", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		modesIntegSetSessions(t, svc, hub, "mac", modesIntegAgentSession("s1abcdef01"))
		modesIntegCallerSession(t, svc, hub, proto.ModeDefault)
		hub.setModesAnswer(func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "changed": true, "applied": "restart"}, nil
		})

		done := modesIntegStart(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s1abcdef", "permission_mode": proto.ModeBypass, "effort": "high",
		})

		ix := modesIntegWaitCard(t, hub)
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
		modesIntegAnswer(t, svc, ix.ID, proto.Resolution{Allow: &allow})
		out := <-done
		if out.err != nil {
			t.Fatalf("agent_modes error: %v", out.err)
		}
		if !strings.Contains(out.text, "Updated") || !strings.Contains(out.text, "restart queued") {
			t.Fatalf("unexpected reply: %s", out.text)
		}
		calls := hub.calls()
		if len(calls) != 1 || calls[0].Method != w.DeviceSessionModes {
			t.Fatalf("calls = %+v", calls)
		}
		p := calls[0].Params
		if p["permission_mode"] != proto.ModeBypass || p["effort"] != "high" {
			t.Fatalf("params = %v", p)
		}
	})

	t.Run("rejects assistant self-approval of permission card", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		modesIntegSetSessions(t, svc, hub, "mac", modesIntegAgentSession("s1abcdef01"))
		modesIntegCallerSession(t, svc, hub, proto.ModePlan)

		done := modesIntegStart(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s1abcdef", "permission_mode": "acceptEdits",
		})

		ix := modesIntegWaitCard(t, hub)
		allow := true
		modesIntegAnswer(t, svc, ix.ID, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant})
		out := <-done
		if out.err != nil {
			t.Fatalf("unexpected error: %v", out.err)
		}
		if strings.Contains(out.text, "Updated") || len(hub.calls()) != 0 {
			t.Fatalf("assistant self-approval bypassed owner gate: res=%q calls=%+v", out.text, hub.calls())
		}
	})

	t.Run("owner decline calls no node RPC", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		modesIntegSetSessions(t, svc, hub, "mac", modesIntegAgentSession("s1abcdef01"))
		modesIntegCallerSession(t, svc, hub, proto.ModeDefault)

		done := modesIntegStart(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s1abcdef", "permission_mode": proto.ModeBypass,
		})

		ix := modesIntegWaitCard(t, hub)
		deny := false
		modesIntegAnswer(t, svc, ix.ID, proto.Resolution{Allow: &deny})
		out := <-done
		if out.err != nil || !strings.Contains(out.text, "declined") {
			t.Fatalf("declined = %q, err = %v", out.text, out.err)
		}
		if len(hub.calls()) != 0 {
			t.Fatalf("node called after decline: %+v", hub.calls())
		}
	})

	t.Run("stopped Claude terminal saves for next start and asks owner for bypass above ceiling", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		stopped := modesIntegAgentSession("s8abcdef01")
		stopped.Status, stopped.State = proto.StatusOffline, proto.StateOffline
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true}
		modesIntegSetSessions(t, svc, hub, "mac", stopped)
		modesIntegCallerSession(t, svc, hub, proto.ModeDefault)
		hub.setModesAnswer(func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "changed": true, "applied": "resume"}, nil
		})

		if res, err := modesIntegRun(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s8abcdef", "model": "opus", "effort": "high",
		}); err != nil || !strings.Contains(res, "saved to take effect on next start") {
			t.Fatalf("stopped model/effort = %q, err = %v", res, err)
		}

		done := modesIntegStart(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s8abcdef", "permission_mode": proto.ModeBypass,
		})
		ix := modesIntegWaitCard(t, hub)
		if !ix.OwnerProposal || ix.ToolName != "agent_modes" || ix.Kind != proto.IxPermission {
			t.Fatalf("card = %+v", ix)
		}
		allow := true
		modesIntegAnswer(t, svc, ix.ID, proto.Resolution{Allow: &allow})
		out := <-done
		if out.err != nil || !strings.Contains(out.text, "saved to take effect on next start") {
			t.Fatalf("bypass approval = %q, err = %v", out.text, out.err)
		}
	})

	t.Run("stopped terminal narrows to plan directly inside the ceiling", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		stopped := modesIntegAgentSession("s8abcdef01")
		stopped.Status, stopped.State = proto.StatusOffline, proto.StateOffline
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true}
		modesIntegSetSessions(t, svc, hub, "mac", stopped)
		hub.setModesAnswer(func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "changed": true, "applied": "resume"}, nil
		})

		res, err := modesIntegRun(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s8abcdef", "permission_mode": "plan",
		})
		if err != nil || !strings.Contains(res, "saved to take effect on next start") {
			t.Fatalf("plan direct save = %q, err = %v", res, err)
		}
		modesIntegRequireNoCard(t, hub)
		calls := hub.calls()
		if len(calls) != 1 || calls[0].Params["permission_mode"] != "plan" {
			t.Fatalf("calls = %+v", calls)
		}
	})
}

func TestAgentSendPerTurnEffort(t *testing.T) {
	hub := newModesIntegHub()
	svc, _ := modesIntegService(t, hub, nil)
	s1 := modesIntegAgentSession("s1abcdef01")
	s1.Effort, s1.Efforts = "high", []string{"low", "high", "max"}
	modesIntegSetSessions(t, svc, hub, "mac", s1)

	// 1. Different effort calls session.modes before session.send, omits steer, and notes it in receipt.
	res, err := runToolJSON(t, svc, "conv1", "agent_send", map[string]any{
		"machine": "mac", "session_id": "s1abcdef01", "effort": "low", "text": "rebase and check diff",
	})
	if err != nil || !strings.Contains(res, "Effort set to low.") {
		t.Fatalf("agent_send effort=low = (%q, %v)", res, err)
	}
	calls := hub.calls()
	if len(calls) != 2 || calls[0].Method != w.DeviceSessionModes || calls[1].Method != w.DeviceSessionSend ||
		calls[0].Params["effort"] != "low" || calls[0].Params["queue_effort"] != true ||
		calls[1].Params["steer"] != nil || calls[1].Params["wait_for_effort"] != true {
		t.Fatalf("expected session.modes(low,queue_effort) then wait_for_effort session.send, got %+v", calls)
	}

	// 2. Unrelated side conversation (without main/lead/supervisor custody) is refused from changing effort.
	if _, err = runToolJSON(t, svc, "side-conv", "agent_send", map[string]any{
		"machine": "mac", "session_id": "s1abcdef01", "effort": "low", "text": "hi",
	}); err == nil || !strings.Contains(err.Error(), "custody") {
		t.Fatalf("unrelated side conv effort err = %v, want custody refusal", err)
	}

	// 3. Matching effort skips session.modes and goes straight to session.send.
	hub.mu.Lock()
	hub.recordedCalls = nil
	hub.mu.Unlock()
	if res, err = runToolJSON(t, svc, "conv1", "agent_send", map[string]any{
		"machine": "mac", "session_id": "s1abcdef01", "effort": "high", "text": "continue",
	}); err != nil || strings.Contains(res, "Effort") {
		t.Fatalf("same-effort send = (%q, %v)", res, err)
	}
	calls = hub.calls()
	if len(calls) != 1 || calls[0].Method != w.DeviceSessionSend {
		t.Fatalf("expected only session.send on matching effort, got %+v", calls)
	}

	// 4. Unsupported effort is dropped with a receipt notice and the message still sends; a modes RPC failure is
	// advisory too and never withholds the message.
	hub.mu.Lock()
	hub.recordedCalls = nil
	hub.mu.Unlock()
	res, err = runToolJSON(t, svc, "conv1", "agent_send", map[string]any{
		"machine": "mac", "session_id": "s1abcdef01", "effort": "xhigh", "text": "no",
	})
	if err != nil || !strings.Contains(res, "does not support effort") {
		t.Fatalf("unsupported effort = (%q, %v), want send with notice", res, err)
	}
	calls = hub.calls()
	if len(calls) != 1 || calls[0].Method != w.DeviceSessionSend {
		t.Fatalf("unsupported effort should skip modes and send once, got %+v", calls)
	}

	hub.setModesAnswer(func(string, json.RawMessage) (any, error) { return nil, errors.New("rejected") })
	hub.mu.Lock()
	hub.recordedCalls = nil
	hub.mu.Unlock()
	res, err = runToolJSON(t, svc, "conv1", "agent_send", map[string]any{
		"machine": "mac", "session_id": "s1abcdef01", "effort": "max", "text": "plan",
	})
	if err != nil || !strings.Contains(res, "may not have taken effect") {
		t.Fatalf("failed modes = (%q, %v), want send with notice", res, err)
	}
	calls = hub.calls()
	if len(calls) != 2 || calls[0].Method != w.DeviceSessionModes || calls[1].Method != w.DeviceSessionSend {
		t.Fatalf("advisory modes failure should still send once, got %+v", calls)
	}
	if sends := modesIntegSendCalls(hub); len(sends) != 1 {
		t.Fatalf("message was not delivered after failed modes: sends=%+v", sends)
	}
}

func TestAgentModesPrivacySpaceAndTOCTOU(t *testing.T) {
	t.Run("enforces privacy space isolation and isolated-space confirmation", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		healthChat := proto.Session{
			SessionID: "health-chat", MachineID: "server", Cwd: "/home/me/.persona/health",
			Assistant: true, Space: assistant.SpaceHealth, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC(),
		}
		modesIntegSetSessions(t, svc, hub, "server", healthChat)

		healthAgent := modesIntegAgentSession("h1abcdef01")
		healthAgent.Space = assistant.SpaceHealth
		defaultAgent := modesIntegAgentSession("d1abcdef01")
		modesIntegSetSessions(t, svc, hub, "mac", healthAgent, defaultAgent)

		// Default space cannot see or change a Health-space Agent.
		if _, err := modesIntegRun(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": healthAgent.SessionID, "model": "opus",
		}); err == nil || !strings.Contains(err.Error(), "no agent") {
			t.Fatalf("cross-space lookup err = %v, want no agent", err)
		}

		// Health space cannot see default-space Agent.
		if _, err := modesIntegRun(t, svc, "health-chat", map[string]any{
			"machine": "mac", "session_id": defaultAgent.SessionID, "model": "opus",
		}); err == nil || !strings.Contains(err.Error(), "no agent") {
			t.Fatalf("health->default lookup err = %v, want no agent", err)
		}

		// Health space model-only change still requires the outbound gate's owner card.
		hub.setModesAnswer(func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "changed": true}, nil
		})
		done := modesIntegStart(t, svc, "health-chat", map[string]any{
			"machine": "mac", "session_id": healthAgent.SessionID, "model": "opus",
		})
		ix := modesIntegWaitCard(t, hub)
		if !ix.OwnerProposal || ix.ToolName != "agent_modes" {
			t.Fatalf("health outbound card = %+v", ix)
		}
		allow := true
		modesIntegAnswer(t, svc, ix.ID, proto.Resolution{Allow: &allow})
		out := <-done
		if out.err != nil || !strings.Contains(out.text, "model=opus") {
			t.Fatalf("health model change = %q, err = %v", out.text, out.err)
		}
	})

	t.Run("rechecks target after confirmation wait (TOCTOU)", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		s := modesIntegAgentSession("s1abcdef01")
		modesIntegSetSessions(t, svc, hub, "mac", s)
		modesIntegCallerSession(t, svc, hub, proto.ModePlan)

		done := modesIntegStart(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s1abcdef", "permission_mode": "acceptEdits",
		})

		ix := modesIntegWaitCard(t, hub)
		// While the owner card is pending, the target stops on an engine that does not persist offline modes.
		stopped := s
		stopped.Agent = "codex"
		stopped.Status = proto.StatusOffline
		modesIntegSetSessions(t, svc, hub, "mac", stopped)

		allow := true
		modesIntegAnswer(t, svc, ix.ID, proto.Resolution{Allow: &allow})
		out := <-done
		if out.err == nil || !strings.Contains(out.err.Error(), "stopped or is offline") {
			t.Fatalf("TOCTOU stopped err = %v, want stopped refusal", out.err)
		}
		if len(hub.calls()) != 0 {
			t.Fatalf("node called despite target stopping during approval wait: %+v", hub.calls())
		}
	})
}

func TestAgentModesWithinCeilingDirectAndRecorded(t *testing.T) {
	for _, mode := range []string{proto.ModePlan, "acceptEdits", "auto", proto.ModeBypass} {
		t.Run(mode, func(t *testing.T) {
			hub := newModesIntegHub()
			svc, database := modesIntegService(t, hub, nil)
			modesIntegSetSessions(t, svc, hub, "mac", modesIntegAgentSession("s1abcdef01"))
			hub.setModesAnswer(func(string, json.RawMessage) (any, error) {
				return map[string]any{"ok": true, "changed": true}, nil
			})

			res, err := modesIntegRun(t, svc, "conv1", map[string]any{
				"machine": "mac", "session_id": "s1abcdef", "permission_mode": mode,
			})
			if err != nil || !strings.Contains(res, "Updated") {
				t.Fatalf("direct mode %s = %q, err = %v", mode, res, err)
			}
			modesIntegRequireNoCard(t, hub)
			calls := hub.calls()
			if len(calls) != 1 || calls[0].Params["permission_mode"] != mode {
				t.Fatalf("calls = %+v", calls)
			}

			var events []db.WorkEvent
			waitUntil(t, "agent_mode_within_ceiling work event", func() bool {
				all, err := database.WorkEvents(t.Context(), time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range all {
					if event.Kind == "agent_mode_within_ceiling" {
						events = append(events, event)
					}
				}
				return len(events) > 0
			})
			if len(events) != 1 {
				t.Fatalf("audit events = %+v, want one", events)
			}
			if got, _ := events[0].Detail["to"].(string); got != mode {
				t.Fatalf("event to = %v, want %s", events[0].Detail["to"], mode)
			}
			if got, _ := events[0].Detail["ceiling"].(string); got != "full" {
				t.Fatalf("event ceiling = %v, want full", events[0].Detail["ceiling"])
			}
			// The same audited session.modes path carries the assistant actor into the session_mode_changes row;
			// TestAssistantLocalCallsCarryModeActor pins that provenance.
		})
	}
}

func TestAgentModesRestrictedCallerBlocked(t *testing.T) {
	t.Run("meeting guest conversation", func(t *testing.T) {
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, nil)
		modesIntegSetSessions(t, svc, hub, "mac", modesIntegAgentSession("s1abcdef01"))
		modesIntegSetSessions(t, svc, hub, "server", proto.Session{
			SessionID: "conv1", MachineID: "server", Origin: assistant.OriginMeeting,
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC(),
		})

		_, err := modesIntegRun(t, svc, "conv1", map[string]any{
			"machine": "mac", "session_id": "s1abcdef", "permission_mode": proto.ModeBypass,
		})
		if err == nil || !strings.Contains(err.Error(), "guest, Inbox, external-source or unverified") {
			t.Fatalf("guest permission change err = %v", err)
		}
		if len(hub.calls()) != 0 {
			t.Fatalf("node called for a guest: %+v", hub.calls())
		}
	})

	t.Run("inbox-origin conversation", func(t *testing.T) {
		now := time.Now().UTC()
		originSettings := map[string]any{
			"conv1": map[string]any{
				"machine_id": "server",
				"origin":     conversationhistory.OriginInbox,
				"ref":        "lark:f1:1",
				"by":         "start",
				"at":         now,
			},
		}
		hub := newModesIntegHub()
		svc, _ := modesIntegService(t, hub, originSettings)
		modesIntegSetSessions(t, svc, hub, "mac", modesIntegAgentSession("s1abcdef01"))
		modesIntegCallerSession(t, svc, hub, proto.ModeDefault)

		_, err := runToolJSON(t, svc, "conv1", "agent_modes", map[string]any{
			"machine": "mac", "session_id": "s1abcdef", "permission_mode": proto.ModeBypass,
		})
		// The public Tool entry rejects an Inbox conversation before reaching the in-process caller-restriction
		// rule; either refusal proves the Inbox caller cannot change permission modes. The latter predicate is
		// covered directly in task/permconfirm.
		if err == nil || !(strings.Contains(err.Error(), "guest, Inbox, external-source or unverified") ||
			strings.Contains(err.Error(), "Inbox conversations cannot call agent_modes directly")) {
			t.Fatalf("inbox permission change err = %v", err)
		}
		if len(hub.calls()) != 0 {
			t.Fatalf("node called for an Inbox source: %+v", hub.calls())
		}
	})
}

func TestAgentModesOrdinaryDialogIsNotAnApproval(t *testing.T) {
	hub := newModesIntegHub()
	svc, _ := modesIntegService(t, hub, nil)
	blocked := modesIntegAgentSession("s1abcdef01")
	blocked.Status, blocked.State = proto.StatusBlocked, proto.StateIdle
	modesIntegSetSessions(t, svc, hub, "mac", blocked)
	hub.setScreenFail(true)
	hub.setModesAnswer(func(string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "changed": true}, nil
	})

	res, err := modesIntegRun(t, svc, "conv1", map[string]any{
		"machine": "mac", "session_id": "s1abcdef", "permission_mode": "acceptEdits",
	})
	if err != nil || !strings.Contains(res, "Updated") {
		t.Fatalf("ordinary dialog blocked permission change: %q, err=%v", res, err)
	}
	modesIntegRequireNoCard(t, hub)
	calls := hub.calls()
	if len(calls) != 1 {
		t.Fatalf("node calls = %+v", calls)
	}
}

// An escalation on a target not started by Persona still asks the owner even when the supervisor ceiling covers it.
func TestAgentModesEscalationRequiresTrustedTarget(t *testing.T) {
	hub := newModesIntegHub()
	svc, _ := modesIntegService(t, hub, nil)
	s := modesIntegAgentSession("s1abcdef01")
	s.StartedByPersona = false
	modesIntegSetSessions(t, svc, hub, "mac", s)

	modesIntegStart(t, svc, "conv1", map[string]any{
		"machine": "mac", "session_id": "s1abcdef", "permission_mode": proto.ModeBypass,
	})
	ix := modesIntegWaitCard(t, hub)
	if !ix.OwnerProposal || ix.ToolName != "agent_modes" {
		t.Fatalf("expected owner agent_modes card, got %+v", ix)
	}
}
