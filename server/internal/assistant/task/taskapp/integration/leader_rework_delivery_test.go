package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type refusingReworkHub struct{ *readonlyFollowupHub }

func (h *refusingReworkHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionSend {
		return nil, errors.New("worker has exited")
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, call)
}

func TestLeaderOfflineReworkReportsRefusal(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.s = assistant.New(assistant.Options{
		Hub:     &refusingReworkHub{fx.hub},
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return fx.store },
		Logf:    func(string, ...any) {},
	})
	now := time.Now().UTC()
	fx.hub.setSessions("box",
		proto.Session{SessionID: "lead_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
		proto.Session{SessionID: "worker_sess", MachineID: "box", Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app", Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
	)
	fx.seedTodo(db.TodoRow{ID: "todo_leader", Title: "Coordinate rollout", Origin: "conv1", CreatedAt: now, UpdatedAt: now},
		&db.TodoSupervisionRow{TodoID: "todo_leader", Supervisor: "conv1", SupervisorSource: "manual", UpdatedAt: now})
	fx.seedTodo(db.TodoRow{ID: "todo_worker", Title: "Ship code fix", Origin: "box/lead_sess", CreatedAt: now, UpdatedAt: now},
		&db.TodoSupervisionRow{TodoID: "todo_worker", Supervisor: "box/lead_sess", SupervisorSource: "manual", State: "pending_review", UpdatedAt: now})
	fx.store.mu.Lock()
	fx.store.agents = append(fx.store.agents,
		db.TodoAgentRow{TodoID: "todo_leader", MachineID: "box", SessionID: "lead_sess", Source: "leader", LinkedAt: now},
		db.TodoAgentRow{TodoID: "todo_worker", MachineID: "box", SessionID: "worker_sess", Source: "worker", Via: "todo_leader", LinkedAt: now},
	)
	fx.store.mu.Unlock()
	res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(`{"todo_id":"todo_worker","verdict":"rework","note":"Correct the missing totals"}`))
	if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "worker has exited") || !strings.Contains(res.Content[0].Text, "agent_send") {
		t.Fatalf("leader delivery result: %+v", res)
	}
}
