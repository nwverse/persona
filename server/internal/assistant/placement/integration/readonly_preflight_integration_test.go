package integration_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type readonlyPreflightTestHub struct {
	*intTestHub
	startMu  sync.Mutex
	started  []map[string]any
	startErr func(map[string]any) error
}

func (h *readonlyPreflightTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionStart {
		var params map[string]any
		_ = json.Unmarshal(call.Params, &params)
		h.startMu.Lock()
		h.started = append(h.started, params)
		errFn := h.startErr
		h.startMu.Unlock()
		if errFn != nil {
			if err := errFn(params); err != nil {
				return nil, err
			}
		}
	}
	return h.intTestHub.DeviceCall(ctx, call)
}

func (h *readonlyPreflightTestHub) lastStartParams() map[string]any {
	h.startMu.Lock()
	defer h.startMu.Unlock()
	if len(h.started) == 0 {
		return nil
	}
	return h.started[len(h.started)-1]
}

func newReadonlyPreflightService(t *testing.T, launchers []proto.Launcher, startErr func(map[string]any) error) (*assistant.Service, *readonlyPreflightTestHub, *intMemStore) {
	t.Helper()
	ctx := context.Background()
	st := &intMemStore{
		MemStore:       &platformtest.MemStore{},
		plans:          map[string]db.TaskPlanRow{},
		planUpdated:    make(chan db.TaskPlanRow, 32),
		placementAdded: make(chan struct{}, 32),
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":                "main-sess",
		"machine_id":          "box",
		"collaboration_roles": false,
		"prompt_direct":       false,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := &intTestHub{
		devices: []assistant.Device{
			{ID: "box", Name: "Box", Kind: "local", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
		},
		sessions: map[string][]proto.Session{
			"box": {{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"}},
		},
		launchers: map[string][]proto.Launcher{"box": launchers},
		starts:    make(chan string, 16),
	}
	hub := &readonlyPreflightTestHub{intTestHub: baseHub, startErr: startErr}
	devs := &intTestDevices{
		hub: baseHub,
		machines: map[string]*proto.Machine{
			"box": {ID: "box", Name: "Box", Kind: "local", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB}},
		},
		samples: map[string]*proto.MetricSample{
			"box": makeSample(0.5, 32, 8, 0, proto.DiskSpace{Mount: "/", Free: 200 * testGiB, Total: 500 * testGiB}),
		},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	t.Cleanup(svc.Close)
	return svc, hub, st
}

func TestReadonlyPreflightTaskPlanAllowsAllRuntimesWithoutEnforceReadonly(t *testing.T) {
	ctx := context.Background()
	svc, hub, _ := newReadonlyPreflightService(t, []proto.Launcher{
		{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: false},
		{Name: "claude", Agent: "claude", Source: "zshrc", ReadonlyUnsupported: true},
		{Name: "codex", Agent: "codex", Source: "zshrc"},
	}, nil)

	for _, launcher := range []string{"agy", "codex"} {
		args, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Inspect repo " + launcher, "prompt": "Read files only.", "machine": "box", "cwd": "/work/repo",
				"launcher": launcher, "readonly": true, "role": "worker", "goal": "Inspect repo", "user_requested": true, "why": "box",
			}},
		})
		if res := svc.Tool(ctx, assistant.ToolCall{MachineID: "box", SessionID: "main-sess", Name: "task_plan", Arguments: args}); res.IsError {
			t.Fatalf("read-only %s task_plan failed: %s", launcher, toolText(res))
		}
		select {
		case <-hub.starts:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for %s read-only start", launcher)
		}
		if got := hub.lastStartParams(); got["launcher"] != launcher || got["enforce_readonly"] != nil {
			t.Fatalf("%s start params = %v, want launcher=%s without enforce_readonly", launcher, got, launcher)
		}
	}
}
