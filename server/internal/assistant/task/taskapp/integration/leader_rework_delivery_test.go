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
	"github.com/nwverse/persona/server/internal/rpc"
)

type refusingReworkHub struct {
	*readonlyFollowupHub
	send func(context.Context) error
}

func (h *refusingReworkHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionSend {
		return nil, h.send(ctx)
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, call)
}

func leaderReworkFixture(t *testing.T, send func(context.Context) error) *dispositionFixture {
	t.Helper()
	fx := newDispositionFixture(t)
	fx.s = assistant.New(assistant.Options{
		Hub:     &refusingReworkHub{fx.hub, send},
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
	return fx
}

func TestLeaderOfflineReworkReportsRefusal(t *testing.T) {
	fx := leaderReworkFixture(t, func(context.Context) error { return errors.New("worker has exited") })
	res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(`{"todo_id":"todo_worker","verdict":"rework","note":"Correct the missing totals"}`))
	if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "worker has exited") || !strings.Contains(res.Content[0].Text, "retry_rework") {
		t.Fatalf("leader delivery result: %+v", res)
	}
}

func TestLeaderAcceptanceCancelsUnwrittenRework(t *testing.T) {
	entered := make(chan struct{})
	fx := leaderReworkFixture(t, func(ctx context.Context) error {
		close(entered)
		select {
		case <-ctx.Done():
			return rpc.NotSent(ctx.Err())
		case <-time.After(3 * time.Second):
			return errors.New("review held the turn")
		}
	})
	result := make(chan proto.ToolResult, 1)
	go func() {
		result <- callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(`{"todo_id":"todo_worker","verdict":"rework","note":"Correct totals"}`))
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no send")
	}
	res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(`{"todo_id":"todo_worker","verdict":"accepted","note":"Reviewed totals"}`))
	if res.IsError || !strings.Contains(res.Content[0].Text, "accepted") || !strings.Contains(res.Content[0].Text, "unconfirmed") {
		t.Fatal(res)
	}
	if r := <-result; !r.IsError || !strings.Contains(r.Content[0].Text, "context canceled") {
		t.Fatal(r)
	}
}
