package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// contIntegHub is the continuation harness's node: its session.screen read fails so a blocked terminal with no real
// dialog grows no synthetic card, as the root ordinary-dialog test relied on the fake node's unknown-method answer.
type contIntegHub struct {
	*resumeFakeHub
}

func (h *contIntegHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == "session.screen" {
		return nil, errors.New("no screen")
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

type contIntegDevices struct {
	*devices.Devices
	hub *contIntegHub
}

func (d *contIntegDevices) Has(id string) bool         { return id == "server" || id == "box" }
func (d *contIntegDevices) Canonical(id string) string { return id }
func (d *contIntegDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Online: true, Reachable: true},
	}
}
func (d *contIntegDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, d.Has(id)
}
func (d *contIntegDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	rows, ok := d.hub.resumeFakeHub.sessions[id]
	return append([]proto.Session(nil), rows...), ok
}
func (d *contIntegDevices) Session(id, sid string) (proto.Session, bool) {
	sessions, _ := d.Sessions(id)
	for _, c := range sessions {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}
func (d *contIntegDevices) CurrentConnectionListed(id string) bool { return d.Has(id) }
func (d *contIntegDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *contIntegDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: raw})
}

// contIntegContinuesArgs is the root continuesArgs (testkit_task_test.go) with workspace "none", as the proven
// continues_archive_only integration harness uses, so plan resolution does not need a node filesystem probe.
func contIntegContinuesArgs(from string) map[string]any {
	return map[string]any{"tasks": []map[string]any{{
		"title": "接着发版", "prompt": "上一个 Agent 停了，接着把 1.3 版发出去",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "readonly": true,
		"permission": "bypassPermissions", "why": "这个仓库在 box 上",
		"continues": from, "continues_why": "原 Agent 停了",
	}}}
}

// A terminal stopped at an ordinary dialog reports blocked status with no pending interaction; that must not be the
// unresolved-approval blocker for a continuation. The task_plan path runs the same checkContinuationBlockers guard
// (tasks_plan.go) without the root test's direct ensureTaskBrief/checkContinuationBlockers calls.
func TestSameProfileContinuationOrdinaryDialogIsNotAnApproval(t *testing.T) {
	ctx := t.Context()
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "main0001",
		"leaders":              []string{"lead0001"},
		"orchestration_policy": "autonomous",
		"done_delay_ms":        1,
	}); err != nil {
		t.Fatal(err)
	}

	hub := &contIntegHub{resumeFakeHub: newResumeFakeHub()}
	hub.setSessions("server", proto.Session{
		SessionID: "lead0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	devs := &contIntegDevices{Devices: devices.New(devices.Options{}), hub: hub}
	svc := newService(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return database },
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(func() { svc.Close() })
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "lead0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	}}})

	code, body := resumeHTTPJSON(t, svc, http.MethodPost, "/api/v1/todos", map[string]any{"title": "Ship the fix"})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("create todo = %d: %s", code, body)
	}
	var created struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.Todo.ID == "" {
		t.Fatalf("decode created todo: %v body=%s", err, body)
	}
	todoID := created.Todo.ID

	blocked := proto.Session{
		SessionID: "agent01", MachineID: "box", Cwd: "/code/app", Agent: "claude", Launcher: "sub",
		Status: proto.StatusBlocked, State: proto.StateIdle, UpdatedAt: time.Now(),
	}
	// The node list knows the session before the link is bound; the fleet event is pushed after the PUT.
	hub.setSessions("box", blocked)

	if code, body := resumeHTTPJSON(t, svc, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/agent01", map[string]any{}); code != http.StatusOK {
		t.Fatalf("link agent = %d: %s", code, body)
	}

	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "box", Sessions: []proto.Session{blocked}})

	got := readTodoAPI(t, svc, todoID)
	if len(got.Agents) != 1 || got.Agents[0].MachineID != "box" || got.Agents[0].SessionID != "agent01" {
		t.Fatalf("agent link missing after PUT: %+v", got.Agents)
	}

	_, err := runToolJSON(t, svc, "lead0001", "task_plan", contIntegContinuesArgs(todoID))
	if err != nil && strings.Contains(err.Error(), "unresolved approval") {
		t.Fatalf("continuation treated an ordinary dialog as an approval: %v", err)
	}
}
