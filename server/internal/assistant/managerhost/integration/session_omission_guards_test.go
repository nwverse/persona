package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type omissionGuardDevices struct {
	*reconnectSyncDevices
	onCall func(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error)
}

func (d *omissionGuardDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	if d.onCall != nil {
		return d.onCall(ctx, machine, method, params)
	}
	return d.reconnectSyncDevices.CallNode(ctx, machine, method, params)
}

type omissionGuardHub struct {
	*reconnectCaptureHub
	devices []assistant.Device
}

func (h *omissionGuardHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceDevicesList {
		return json.Marshal(map[string]any{"devices": h.devices})
	}
	return h.reconnectCaptureHub.DeviceCall(ctx, call)
}

func toolResultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, block := range res.Content {
		b.WriteString(block.Text)
	}
	return b.String()
}

func TestAgentReadProbeFailsClosedOnIncompleteSessionsList(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	gen := new(byte)
	baseDevs := &reconnectSyncDevices{
		nodes: map[string]*reconnectSyncNode{
			"box": {
				generation: gen,
				connected:  now.Add(-5 * time.Minute),
				sessions: []proto.Session{
					{MachineID: "box", SessionID: "other-live", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now},
				},
			},
		},
	}

	probeIncomplete := true
	probeCalls := 0
	devs := &omissionGuardDevices{
		reconnectSyncDevices: baseDevs,
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method == assistantwire.DeviceSessionsList {
				probeCalls++
				payload := map[string]any{"sessions": []proto.Session{{SessionID: "other-live", Agent: "claude"}}}
				if probeIncomplete {
					payload["incomplete"] = true
				}
				return json.Marshal(payload)
			}
			return json.RawMessage(`{}`), nil
		},
	}
	hub := &omissionGuardHub{
		reconnectCaptureHub: &reconnectCaptureHub{epoch: new(byte), incompleteSessions: true},
		devices:             []assistant.Device{{ID: "box", Name: "box", Online: true, Reachable: true}},
	}
	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})

	// 1. While the cached device snapshot itself is incomplete, PhysicalSessionUnlisted fails closed
	//    without calling the node or claiming confirmed absence.
	baseDevs.mu.Lock()
	baseDevs.nodes["box"].incomplete = true
	baseDevs.mu.Unlock()
	res := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "agent_read",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"active-worker-1"}`),
	})
	text := toolResultText(res)
	if !res.IsError || !strings.Contains(text, "live status is unknown") || probeCalls != 0 {
		t.Fatalf("agent_read on incomplete cached snapshot = (err=%v, probes=%d, text=%q), want unknown with 0 probes",
			res.IsError, probeCalls, text)
	}

	// 2. When cached snapshot is complete but live node sessions.list fallback replies incomplete=true,
	//    probeUnlistedSession must still return unknown rather than "no agent".
	baseDevs.mu.Lock()
	baseDevs.nodes["box"].incomplete = false
	baseDevs.mu.Unlock()
	res = svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "agent_read",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"active-worker-1"}`),
	})
	text = toolResultText(res)
	if !res.IsError || !strings.Contains(text, "live status is unknown") || probeCalls != 1 {
		t.Fatalf("agent_read on incomplete node probe = (err=%v, probes=%d, text=%q), want unknown with 1 probe",
			res.IsError, probeCalls, text)
	}

	// 3. Once the live node returns a complete sessions.list omitting the session, absence is confirmed.
	probeIncomplete = false
	res = svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "agent_read",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"active-worker-1"}`),
	})
	text = toolResultText(res)
	if !res.IsError || !strings.Contains(text, "no agent active-worker-1") || probeCalls != 2 {
		t.Fatalf("agent_read on complete absent probe = (err=%v, probes=%d, text=%q), want confirmed missing with 2 probes",
			res.IsError, probeCalls, text)
	}
}
