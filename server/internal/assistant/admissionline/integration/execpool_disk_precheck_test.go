package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type diskPrecheckHub struct {
	*poolScopeHub
	devs             *diskPrecheckDevices
	failInventory    atomic.Bool
	inventoryOutages atomic.Int32
}

func (h *diskPrecheckHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceDevicesList && h.failInventory.Load() {
		h.inventoryOutages.Add(1)
		return nil, errors.New("temporary inventory outage")
	}
	if call.Method == "task.workspace.capabilities" && h.devs != nil {
		return h.devs.CallNode(ctx, call.Device, call.Method, call.Params)
	}
	return h.poolScopeHub.DeviceCall(ctx, call)
}

type diskPrecheckDevices struct {
	*poolScopeDevices
	wsMu     sync.Mutex
	cloneCap map[string]taskworkspace.Capabilities
	capCalls []string
}

func (d *diskPrecheckDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == "task.workspace.capabilities" {
		canon := d.Canonical(machine)
		d.wsMu.Lock()
		d.capCalls = append(d.capCalls, canon)
		capVal := d.cloneCap[canon]
		d.wsMu.Unlock()
		return json.Marshal(capVal)
	}
	return d.poolScopeDevices.CallNode(ctx, machine, method, params)
}

func (d *diskPrecheckDevices) takeCapCalls() []string {
	d.wsMu.Lock()
	defer d.wsMu.Unlock()
	out := slices.Clone(d.capCalls)
	d.capCalls = nil
	return out
}

func (d *diskPrecheckDevices) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall {
		return nil, false, nil
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, true, err
	}
	out, err := d.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}

type diskPrecheckStore struct {
	*poolScopeStore
	sets               map[string]repository.TaskSet
	failReadsRemaining atomic.Int32
	claimReads         atomic.Int32
}

func (s *diskPrecheckStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	return s.sets[id], nil
}
func (*diskPrecheckStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}
func (*diskPrecheckStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}
func (*diskPrecheckStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}
func (s *diskPrecheckStore) ListExecutionPoolReservations(context.Context, func(string, string, string, string, int64, time.Duration)) error {
	s.claimReads.Add(1)
	if s.failReadsRemaining.Add(-1) >= 0 {
		return errors.New("temporary reservation read failure")
	}
	return nil
}
func (*diskPrecheckStore) PutExecutionPoolReservation(context.Context, string, string, string, time.Duration) error {
	return nil
}
func (*diskPrecheckStore) DeleteExecutionPoolReservation(context.Context, string) error { return nil }
func (*diskPrecheckStore) DeleteExpiredExecutionPoolReservation(context.Context, string) error {
	return nil
}
func (s *diskPrecheckStore) TaskPlansMadeSince(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(s.plans))
	for _, row := range s.plans {
		row.Tasks = slices.Clone(row.Tasks)
		out = append(out, row)
	}
	return out, nil
}

type diskPrecheckEnv struct {
	t    *testing.T
	svc  *assistant.Service
	hub  *diskPrecheckHub
	devs *diskPrecheckDevices
	st   *diskPrecheckStore
	peer *rpc.Peer
}

func newDiskPrecheckEnv(t *testing.T, withBus bool, launchers map[string][]proto.Launcher) *diskPrecheckEnv {
	t.Helper()
	requireExecutionPoolsModule(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	baseHub := newPoolScopeHub()
	baseHub.sessions["machine-a"] = append(baseHub.sessions["machine-a"], proto.Session{
		SessionID: "dir-clone", MachineID: "machine-a", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/tmp/app",
	})
	hub := &diskPrecheckHub{poolScopeHub: baseHub}
	baseDevs := newPoolScopeDevices(baseHub)
	devs := &diskPrecheckDevices{
		poolScopeDevices: baseDevs,
		cloneCap:         map[string]taskworkspace.Capabilities{},
	}
	hub.devs = devs
	st := &diskPrecheckStore{
		poolScopeStore: &poolScopeStore{
			MemStore:    &platformtest.MemStore{},
			planUpdated: make(chan db.TaskPlanRow, 32),
		},
		sets: map[string]repository.TaskSet{},
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":            "machine-a",
		"main":                  "main-sess",
		"leaders":               []string{"dir-clone"},
		"auto_supervision_mode": "all",
		"orchestration_policy":  permissions.OrchestrationAutonomous,
	}); err != nil {
		t.Fatal(err)
	}
	if launchers == nil {
		launchers = map[string][]proto.Launcher{
			"machine-a": {{Name: "agy", Agent: "agy"}, {Name: "claude", Agent: "claude"}},
			"machine-b": {{Name: "agy", Agent: "agy"}, {Name: "claude", Agent: "claude"}},
		}
	}
	if err := st.PutSetting(ctx, models.LaunchersZshrcKey, launchers); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.admission", map[string]any{
		"enabled":              true,
		"max_claude_procs":     40,
		"hub_max_claude_procs": 40,
		"min_free_disk_bytes":  10,
	}); err != nil {
		t.Fatal(err)
	}

	var svc *assistant.Service
	var peer *rpc.Peer
	if withBus {
		peerReady := make(chan *rpc.Peer, 1)
		wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			conn := bus.NewConn(r.Context(), ws)
			p := rpc.New("hub", conn)
			p.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
				switch method {
				case assistantwire.MethodHello:
					select {
					case peerReady <- p:
					default:
					}
					return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "machine-a"}}, nil
				case assistantwire.MethodDevice:
					var call assistant.DeviceCall
					if err := json.Unmarshal(params, &call); err != nil {
						return nil, err
					}
					return hub.DeviceCall(reqCtx, call)
				default:
					return map[string]any{"ok": true}, nil
				}
			}
			_ = p.Serve(r.Context(), conn)
		}))
		t.Cleanup(wsSrv.Close)

		bh := assistant.NewBusHub(assistant.BusOptions{
			ID:      "assistant",
			Hub:     wsSrv.URL,
			Token:   "test-token",
			Devices: devs,
			Logf:    func(string, ...any) {},
		})
		svc = assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     bh,
			Devices: devs,
			Store:   func() assistant.Store { return st },
			Logf:    func(string, ...any) {},
		})
		serveDone := make(chan struct{})
		go func() {
			defer close(serveDone)
			_ = bh.Serve(ctx, svc)
		}()
		t.Cleanup(func() { cancel(); <-serveDone })

		select {
		case peer = <-peerReady:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for BusHub peer")
		}
		deadline := time.Now().Add(5 * time.Second)
		ready := false
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for time.Now().Before(deadline) {
			var res proto.ExecutionPoolResolveResult
			err := peer.Call(ctx, assistantwire.MethodExecutionPoolResolve, assistantwire.ExecutionPoolResolveParams{
				Request: proto.ExecutionPoolResolveRequest{Pool: "nonexistent"},
				Lang:    "en",
			}, &res)
			if err != nil && strings.Contains(strings.ToLower(err.Error()), "no such") {
				ready = true
				break
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatal("context cancelled waiting for BusHub execution.pool_resolve readiness")
			}
		}
		if !ready {
			t.Fatal("timed out waiting for BusHub execution.pool_resolve readiness")
		}
	} else {
		svc = assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     hub,
			Devices: devs,
			Store:   func() assistant.Store { return st },
			Logf:    func(string, ...any) {},
		})
	}

	e := &diskPrecheckEnv{t: t, svc: svc, hub: hub, devs: devs, st: st, peer: peer}
	e.resetDiskSamples()
	return e
}

func (e *diskPrecheckEnv) resetDiskSamples() {
	e.devs.mu.Lock()
	for id, free := range map[string]int64{"machine-a": 9, "machine-b": 10} {
		procs := 0
		load := 0.2
		e.devs.samples[id] = &proto.MetricSample{
			T:           time.Now().Unix(),
			Load:        &load,
			MemTotal:    64 * diskGiB,
			MemUsed:     8 * diskGiB,
			ClaudeProcs: &procs,
			Disks: []proto.DiskSpace{
				{Mount: "/", Total: 100, Free: 80},
				{Mount: "/data", Total: 100, Free: free},
			},
		}
	}
	e.devs.mu.Unlock()
	e.putAdmission(map[string]any{
		"enabled":              true,
		"max_claude_procs":     40,
		"hub_max_claude_procs": 40,
		"min_free_disk_bytes":  10,
	})
}

func (e *diskPrecheckEnv) callHTTP(method, path, body string) (int, string) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	e.svc.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *diskPrecheckEnv) putAdmission(adm map[string]any) {
	e.t.Helper()
	code, raw := e.callHTTP(http.MethodGet, "/api/v1/assistant/admission", "")
	if code != http.StatusOK {
		e.t.Fatalf("GET /api/v1/assistant/admission = %d %s", code, raw)
	}
	var view struct {
		Settings struct {
			Revision int64 `json:"revision"`
		} `json:"settings"`
	}
	if err := json.Unmarshal([]byte(raw), &view); err != nil {
		e.t.Fatalf("decode admission view: %v (%s)", err, raw)
	}
	payload, err := json.Marshal(map[string]any{
		"expected_revision": view.Settings.Revision,
		"settings":          adm,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if code, body := e.callHTTP(http.MethodPut, "/api/v1/assistant/admission", string(payload)); code != http.StatusOK {
		e.t.Fatalf("PUT /api/v1/assistant/admission = %d %s", code, body)
	}
}

func (e *diskPrecheckEnv) putPool(id, body string) {
	e.t.Helper()
	if code, raw := e.callHTTP(http.MethodPut, "/api/v1/execution/pools/"+id, body); code != http.StatusOK {
		e.t.Fatalf("PUT /api/v1/execution/pools/%s = %d %s", id, code, raw)
	}
}

func (e *diskPrecheckEnv) resolveHTTP(body string) proto.ExecutionPoolResolveResult {
	e.t.Helper()
	code, raw := e.callHTTP(http.MethodPost, "/api/v1/execution/pools/resolve", body)
	if code != http.StatusOK {
		e.t.Fatalf("POST /api/v1/execution/pools/resolve = %d %s", code, raw)
	}
	var res proto.ExecutionPoolResolveResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		e.t.Fatalf("decode resolve result: %v (%s)", err, raw)
	}
	return res
}

func (e *diskPrecheckEnv) poolView(id string) proto.ExecutionPoolView {
	e.t.Helper()
	code, raw := e.callHTTP(http.MethodGet, "/api/v1/execution/pools", "")
	if code != http.StatusOK {
		e.t.Fatalf("GET /api/v1/execution/pools = %d %s", code, raw)
	}
	var cat proto.ExecutionPoolCatalogView
	if err := json.Unmarshal([]byte(raw), &cat); err != nil {
		e.t.Fatalf("decode catalog: %v (%s)", err, raw)
	}
	for _, p := range cat.Pools {
		if p.ID.String() == id {
			return p
		}
	}
	e.t.Fatalf("pool %q not found", id)
	return proto.ExecutionPoolView{}
}

func (e *diskPrecheckEnv) reserveBus(req proto.ExecutionPoolResolveRequest) assistantwire.ExecutionPoolReserveResult {
	e.t.Helper()
	var out assistantwire.ExecutionPoolReserveResult
	if err := e.peer.Call(context.Background(), assistantwire.MethodExecutionPoolReserve, assistantwire.ExecutionPoolResolveParams{
		Request: req,
		Lang:    "en",
	}, &out); err != nil {
		e.t.Fatalf("execution.pool_reserve: %v", err)
	}
	return out
}

func (e *diskPrecheckEnv) releaseBus(id assistantwire.ExecutionPoolReservationID) bool {
	e.t.Helper()
	var out assistantwire.ExecutionPoolReleaseResult
	if err := e.peer.Call(context.Background(), assistantwire.MethodExecutionPoolRelease, assistantwire.ExecutionPoolReleaseParams{
		ReservationID: id,
	}, &out); err != nil {
		e.t.Fatalf("execution.pool_release: %v", err)
	}
	return out.Released
}

func (e *diskPrecheckEnv) agentStart(args map[string]any) proto.ToolResult {
	e.t.Helper()
	raw, _ := json.Marshal(args)
	return e.svc.Tool(context.Background(), assistant.ToolCall{
		Name:      "agent_start",
		MachineID: "machine-a",
		SessionID: "main-sess",
		Arguments: raw,
	})
}

func (e *diskPrecheckEnv) taskPlan(tasks []map[string]any) proto.ToolResult {
	e.t.Helper()
	return e.taskPlanWithContext(context.Background(), tasks)
}

func (e *diskPrecheckEnv) taskPlanWithContext(ctx context.Context, tasks []map[string]any) proto.ToolResult {
	e.t.Helper()
	raw, _ := json.Marshal(map[string]any{"tasks": tasks})
	return e.svc.Tool(ctx, assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "machine-a",
		SessionID: "dir-clone",
		Arguments: raw,
	})
}

func (e *diskPrecheckEnv) drainStart(timeout time.Duration) (poolScopeStart, bool) {
	select {
	case st := <-e.hub.starts:
		return st, true
	case <-time.After(timeout):
		return poolScopeStart{}, false
	}
}

func TestExecutionPoolDiskPrecheck(t *testing.T) {
	e := newDiskPrecheckEnv(t, true, nil)
	e.putPool("both", `{
		"member_mode":"explicit","machines":["machine-a","machine-b"],"max_concurrent_tasks":1,
		"spec":{"runtime":"agy","channel":"native:agy"},"launcher":"agy"}`)
	const sticky = `{"pool":"both","sticky_machine":"machine-a"}`

	t.Run("low sticky loses to member exactly at floor", func(t *testing.T) {
		e.resetDiskSamples()
		res := e.resolveHTTP(sticky)
		if res.Machine != "machine-b" || res.StickyHit || len(res.Checks) != 2 || res.Checks[0].Level != proto.CombinationBlocked || !strings.Contains(res.Checks[0].Reason, "/data") {
			t.Fatalf("disk failover: %+v", res)
		}
		if view := e.poolView("both"); view.ActiveTasks != 0 {
			t.Fatalf("resolve took an admission claim: active=%d", view.ActiveTasks)
		}
		startRes := e.agentStart(map[string]any{"pool": "both", "cwd": "/tmp/work", "prompt": "Auto pool start"})
		if startRes.IsError {
			t.Fatalf("auto pool start failed: %+v", startRes)
		}
		if st, ok := e.drainStart(3 * time.Second); !ok || st.machine != "machine-b" {
			t.Fatalf("expected start on machine-b, got (%+v, %v)", st, ok)
		}

		// The sample can drop between pool resolution and final admission.
		e.devs.mu.Lock()
		e.devs.samples["machine-b"].Disks[1].Free = 1
		e.devs.mu.Unlock()
		finalBlocked := e.agentStart(map[string]any{"machine": "machine-b", "launcher": "agy", "cwd": "/tmp/work", "prompt": "Final admission recheck"})
		if !finalBlocked.IsError || len(finalBlocked.Content) == 0 || !strings.Contains(finalBlocked.Content[0].Text, "/data") {
			t.Fatalf("final admission ignored the new disk reading: %+v", finalBlocked)
		}
	})

	t.Run("all low take no reservation", func(t *testing.T) {
		e.resetDiskSamples()
		e.devs.mu.Lock()
		e.devs.samples["machine-b"].Disks[1].Free = 1
		e.devs.mu.Unlock()

		out := e.reserveBus(proto.ExecutionPoolResolveRequest{Pool: "both"})
		if out.ReservationID != "" || out.Result.Machine != "" || out.Result.Verdict.Level != proto.CombinationBlocked || out.Result.Reason != "no_ready_machine" {
			t.Fatalf("all low reserve: %+v", out)
		}
		if view := e.poolView("both"); view.ActiveTasks != 0 {
			t.Fatalf("all low leaked reservation: active=%d", view.ActiveTasks)
		}
		if res := e.agentStart(map[string]any{"pool": "both", "cwd": "/tmp/work", "prompt": "All low automatic"}); !res.IsError {
			t.Fatalf("automatic start passed with all disks low: %+v", res)
		}
	})

	t.Run("singleton preference cannot pin through HTTP or auto reserve", func(t *testing.T) {
		e.resetDiskSamples()
		for _, raw := range []string{
			`{"pool":"both","allowed_machines":["machine-a"],"sticky_machine":"machine-a","machine_selection":"pinned"}`,
			`{"pool":"both","allowed_machines":["machine-a"],"sticky_machine":"machine-a"}`,
		} {
			preview := e.resolveHTTP(raw)
			if preview.Machine != "" || preview.Verdict.Level != proto.CombinationBlocked || len(preview.Checks) != 1 || !strings.Contains(preview.Checks[0].Reason, "/data") {
				t.Fatalf("public preview accepted pin for %s: %+v", raw, preview)
			}
		}
		out := e.reserveBus(proto.ExecutionPoolResolveRequest{
			Pool:             "both",
			MachineSelection: proto.ExecutionPoolMachineSelectionAuto,
			AllowedMachines:  []string{"machine-a"},
			StickyMachine:    "machine-a",
		})
		if out.ReservationID != "" || out.Result.Machine != "" || out.Result.Verdict.Level != proto.CombinationBlocked || e.poolView("both").ActiveTasks != 0 {
			t.Fatalf("automatic reservation bypassed disk check: %+v", out)
		}
	})

	t.Run("legacy N-1 hub omits machine_selection and preserves explicit pin pass-through", func(t *testing.T) {
		e.resetDiskSamples()
		// An older hub binding an explicit machine_id omits machine_selection and sends a singleton AllowedMachines list.
		pinnedOut := e.reserveBus(proto.ExecutionPoolResolveRequest{
			Pool:            "both",
			AllowedMachines: []string{"machine-a"},
			StickyMachine:   "machine-a",
		})
		if pinnedOut.ReservationID == "" || pinnedOut.Result.Machine != "machine-a" || e.poolView("both").ActiveTasks != 1 {
			t.Fatalf("legacy N-1 explicit pin should keep pass-through: %+v", pinnedOut)
		}
		if !e.releaseBus(pinnedOut.ReservationID) {
			t.Fatalf("failed to release legacy reservation %s", pinnedOut.ReservationID)
		}
		// An older hub sending an unconstrained or multi-machine automatic request still fails over off low-disk machine-a.
		autoOut := e.reserveBus(proto.ExecutionPoolResolveRequest{
			Pool:            "both",
			AllowedMachines: []string{"machine-a", "machine-b"},
			StickyMachine:   "machine-a",
		})
		if autoOut.ReservationID == "" || autoOut.Result.Machine != "machine-b" {
			t.Fatalf("legacy N-1 multi-machine request should fail over to machine-b: %+v", autoOut)
		}
		if !e.releaseBus(autoOut.ReservationID) {
			t.Fatalf("failed to release legacy auto reservation %s", autoOut.ReservationID)
		}
	})

	t.Run("explicit pin wins over previous preference and holds one slot", func(t *testing.T) {
		e.resetDiskSamples()
		req := proto.ExecutionPoolResolveRequest{
			Pool:             "both",
			MachineSelection: proto.ExecutionPoolMachineSelectionPinned,
			AllowedMachines:  []string{"machine-a"},
			StickyMachine:    "machine-b",
		}
		out := e.reserveBus(req)
		if out.ReservationID == "" || out.Result.Machine != "machine-a" || out.Result.StickyHit || out.Result.Saturated || e.poolView("both").ActiveTasks != 1 {
			t.Fatalf("pinned reservation: %+v (active=%d)", out, e.poolView("both").ActiveTasks)
		}
		defer func() {
			if !e.releaseBus(out.ReservationID) {
				t.Fatalf("failed to release reservation %s", out.ReservationID)
			}
		}()
		next := e.reserveBus(req)
		if next.ReservationID != "" || !next.Result.Saturated {
			t.Fatalf("second pinned reservation should saturate: %+v", next)
		}
	})

	t.Run("explicit machine stays pinned", func(t *testing.T) {
		e.resetDiskSamples()
		// Display name "host-a" pins machine-a; pool selection must not drift to machine-b, and final admission blocks machine-a on /data.
		res := e.agentStart(map[string]any{"pool": "both", "machine": "host-a", "cwd": "/tmp/work", "prompt": "Pinned host-a"})
		if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "/data") {
			t.Fatalf("expected pinned host-a to stay on machine-a and hit final disk line: %+v", res)
		}
		if st, ok := e.drainStart(150 * time.Millisecond); ok {
			t.Fatalf("pinned machine-a drifted to %+v", st)
		}
	})

	t.Run("disabled floor and machine exemption", func(t *testing.T) {
		e.resetDiskSamples()
		for _, adm := range []map[string]any{
			{"enabled": true, "max_claude_procs": 40, "hub_max_claude_procs": 40, "min_free_disk_bytes": 0},
			{"enabled": true, "max_claude_procs": 40, "hub_max_claude_procs": 40, "min_free_disk_bytes": 10, "machines": map[string]any{"machine-a": map[string]any{"min_free_disk_bytes": 0}}},
			{"enabled": false, "max_claude_procs": 40, "hub_max_claude_procs": 40, "min_free_disk_bytes": 10},
		} {
			e.putAdmission(adm)
			if res := e.resolveHTTP(sticky); res.Machine != "machine-a" || !res.StickyHit {
				t.Fatalf("disabled disk line %+v: %+v", adm, res)
			}
		}
	})

	t.Run("machine window overrides static exemption", func(t *testing.T) {
		e.resetDiskSamples()
		// Pick a timezone where local hour is in [2, 21] so [h-1:00, h+1:00] never crosses midnight.
		var tzName string
		var startStr, endStr string
		now := time.Now()
		for _, cand := range []string{"UTC", "Asia/Tokyo", "America/New_York"} {
			loc, err := time.LoadLocation(cand)
			if err != nil {
				continue
			}
			local := now.In(loc)
			if h := local.Hour(); h >= 2 && h <= 21 {
				tzName = cand
				startStr = time.Date(2000, 1, 1, h-1, 0, 0, 0, loc).Format("15:04")
				endStr = time.Date(2000, 1, 1, h+1, 0, 0, 0, loc).Format("15:04")
				break
			}
		}
		if tzName == "" {
			t.Fatal("no candidate timezone had local hour in [2, 21]")
		}
		e.putAdmission(map[string]any{
			"enabled":              true,
			"max_claude_procs":     40,
			"hub_max_claude_procs": 40,
			"timezone":             tzName,
			"machines": map[string]any{
				"machine-a": map[string]any{
					"min_free_disk_bytes": 0,
					"windows": []map[string]any{
						{"start": startStr, "end": endStr, "min_free_disk_bytes": 10},
					},
				},
			},
		})
		if res := e.resolveHTTP(sticky); res.Machine != "machine-b" {
			t.Fatalf("active machine window (%s %s-%s): %+v", tzName, startStr, endStr, res)
		}
	})

	t.Run("missing and stale writable reading", func(t *testing.T) {
		e.resetDiskSamples()
		e.devs.mu.Lock()
		e.devs.samples["machine-a"].Disks = nil
		e.devs.samples["machine-a"].DiskTotal = 100
		e.devs.mu.Unlock()
		if res := e.resolveHTTP(sticky); res.Machine != "machine-b" {
			t.Fatalf("missing disk list: %+v", res)
		}
		e.devs.mu.Lock()
		e.devs.samples["machine-a"] = nil
		e.devs.mu.Unlock()
		if res := e.resolveHTTP(sticky); res.Machine != "machine-b" {
			t.Fatalf("nil sample: %+v", res)
		}
		e.resetDiskSamples()
		e.devs.mu.Lock()
		e.devs.samples["machine-a"].Disks = slices.Clone(e.devs.samples["machine-b"].Disks)
		e.devs.samples["machine-a"].T = time.Now().Add(-time.Hour).Unix()
		e.devs.mu.Unlock()
		if res := e.resolveHTTP(sticky); res.Machine != "machine-b" {
			t.Fatalf("stale disk sample: %+v", res)
		}
	})

	t.Run("roomier machine outside pool or allowlist", func(t *testing.T) {
		e.resetDiskSamples()
		e.devs.mu.Lock()
		e.devs.samples["machine-b"].Disks[1].Free = 99
		e.devs.mu.Unlock()
		e.putPool("one", `{
			"member_mode":"explicit","machines":["machine-a"],
			"spec":{"runtime":"agy","channel":"native:agy"},"launcher":"agy"}`)
		for _, req := range []string{
			`{"pool":"one","sticky_machine":"machine-b"}`,
			`{"pool":"both","allowed_machines":["machine-a"]}`,
		} {
			res := e.resolveHTTP(req)
			if res.Machine != "" || res.Verdict.Level != proto.CombinationBlocked || len(res.Checks) != 1 || res.Checks[0].Machine != "machine-a" {
				t.Fatalf("escaped membership or allowlist for %s: %+v", req, res)
			}
		}
	})
}

func seedCloneableTodo(t *testing.T, e *diskPrecheckEnv, title, cloneMachine string) string {
	t.Helper()
	ctx := context.Background()
	repoID := repository.Identity{Provider: "github", Path: "example/app", CanonicalURL: "https://github.com/example/app"}
	if err := e.st.PutSetting(ctx, "assistant.repositories", map[string]any{
		"revision": 1,
		"repositories": []map[string]any{{
			"id":        "repo_app",
			"identity":  repoID,
			"clone_url": "https://github.com/example/app.git",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"title": title, "conversation_id": "self", "audience": "autonomous"})
	res := e.svc.Tool(ctx, assistant.ToolCall{
		Name:      "todo_create",
		MachineID: "machine-a",
		SessionID: "dir-clone",
		Arguments: raw,
	})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("todo_create(%q) failed: %+v", title, res)
	}
	code, body := e.callHTTP(http.MethodGet, "/api/v1/todos", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d %s", code, body)
	}
	var list struct {
		Todos []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"todos"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, body)
	}
	todoID := ""
	for i := len(list.Todos) - 1; i >= 0; i-- {
		if list.Todos[i].Title == title {
			todoID = list.Todos[i].ID
			break
		}
	}
	if todoID == "" {
		t.Fatalf("could not find created todo %q in %s (tool=%q)", title, body, res.Content[0].Text)
	}
	e.st.sets[todoID] = repository.TaskSet{
		TodoID: todoID,
		Repositories: []repository.TaskRepository{{
			RepoID:        "repo_app",
			BindingOrigin: "explicit",
			SourceSnapshot: repository.SourceSnapshot{
				Identity: repoID,
				CloneURL: "https://github.com/example/app.git",
			},
		}},
	}
	e.devs.wsMu.Lock()
	e.devs.cloneCap[cloneMachine] = taskworkspace.Capabilities{Capability: taskworkspace.Capability, LocalGit: true, Start: true}
	e.devs.wsMu.Unlock()
	return todoID
}

func TestApplyTaskPoolDiskPrecheckCloneFailClosed(t *testing.T) {
	t.Run("clone controls", func(t *testing.T) {
		e := newDiskPrecheckEnv(t, false, nil)
		cloneTodoID := seedCloneableTodo(t, e, "Clone control todo", "machine-b")
		e.putPool("only-b", `{
			"member_mode":"explicit","machines":["machine-b"],
			"spec":{"runtime":"agy","channel":"native:agy"},"launcher":"agy"}`)
		// Control 1: real placement conflict without node workspace support fails closed in applyTaskPool.
		e.devs.wsMu.Lock()
		e.devs.cloneCap["machine-b"] = taskworkspace.Capabilities{}
		e.devs.wsMu.Unlock()
		noCapRes := e.taskPlan([]map[string]any{{
			"title": "Clone blocked without cap", "prompt": "Should fail closed", "role": "worker",
			"goal": "Verify fail closed", "done_when": []string{"Done"},
			"pool": "only-b", "machine": "machine-a", "cwd": "/tmp/app", "todo_id": cloneTodoID,
		}})
		if !noCapRes.IsError || len(noCapRes.Content) == 0 || strings.Contains(noCapRes.Content[0].Text, "task_workspace_store_unavailable") {
			t.Fatalf("expected placement conflict refusal without workspace support, got: %+v", noCapRes)
		}
		if calls := e.devs.takeCapCalls(); !slices.Equal(calls, []string{"machine-b"}) {
			t.Fatalf("expected capability probe on machine-b for real placement conflict, got: %v", calls)
		}
		// Control 2: enabling node workspace support on machine-b lets applyTaskPool clone onto machine-b (workspace.mode=new)
		// and advance past applyTaskPool into workspace dispatch normalization (which hits the stubbed workspace store).
		e.devs.wsMu.Lock()
		e.devs.cloneCap["machine-b"] = taskworkspace.Capabilities{Capability: taskworkspace.Capability, LocalGit: true, Start: true}
		e.devs.wsMu.Unlock()
		cloneRes := e.taskPlan([]map[string]any{{
			"title": "Clone control", "prompt": "Clone onto machine-b", "role": "worker",
			"goal": "Verify clone path", "done_when": []string{"Done"},
			"pool": "only-b", "machine": "machine-a", "cwd": "/tmp/app", "todo_id": cloneTodoID,
		}})
		if !cloneRes.IsError || len(cloneRes.Content) == 0 || !strings.Contains(cloneRes.Content[0].Text, "task_workspace_store_unavailable") {
			t.Fatalf("expected applyTaskPool clone onto machine-b to advance to workspace dispatch, got: %+v", cloneRes)
		}
		if calls := e.devs.takeCapCalls(); !slices.Equal(calls, []string{"machine-b", "machine-b"}) {
			t.Fatalf("expected positive clone control to probe machine-b capabilities in clone + dispatch, got: %v", calls)
		}
	})

	t.Run("claim read failure then recovery", func(t *testing.T) {
		e := newDiskPrecheckEnv(t, false, nil)
		// Keep reservation restoration failing during setup so the first task_plan exercises failure -> recovery.
		e.st.failReadsRemaining.Store(100)
		e.putPool("both", `{
			"member_mode":"explicit","machines":["machine-a","machine-b"],
			"spec":{"runtime":"agy","channel":"native:agy"},"launcher":"agy"}`)
		if code, raw := e.callHTTP(http.MethodPut, "/api/v1/execution/topology", `{
			"project_routes":[{"id":"site","name":"Site","machines":["machine-a"]}]}`); code != http.StatusOK {
			t.Fatalf("save topology: %d %s", code, raw)
		}
		diskTodoID := seedCloneableTodo(t, e, "Constrained disk todo", "machine-b")
		e.st.claimReads.Store(0)
		e.st.failReadsRemaining.Store(1)

		planTask := func(todoID string) proto.ToolResult {
			return e.taskPlan([]map[string]any{{
				"title": "Constrained disk check", "prompt": "Check disk", "role": "worker",
				"goal": "Respect project route", "done_when": []string{"Done"},
				"pool": "both", "project": "site", "cwd": "/tmp/app", "todo_id": todoID,
			}})
		}

		res1 := planTask(diskTodoID)
		if !res1.IsError || len(res1.Content) == 0 || !strings.Contains(res1.Content[0].Text, "/data") {
			t.Fatalf("expected disk refusal without cloning on first claim read error, got: %+v", res1)
		}
		if got := e.st.claimReads.Load(); got != 1 {
			t.Fatalf("claim reads = %d, want 1 (no clone retry)", got)
		}
		if calls := e.devs.takeCapCalls(); len(calls) != 0 {
			t.Fatalf("disk refusal probed clone destination: %v", calls)
		}
		if st, ok := e.drainStart(100 * time.Millisecond); ok {
			t.Fatalf("unexpected start on disk refusal: %+v", st)
		}

		res2 := planTask(diskTodoID)
		if !res2.IsError || len(res2.Content) == 0 || !strings.Contains(res2.Content[0].Text, "/data") {
			t.Fatalf("expected disk refusal after claim read recovery, got: %+v", res2)
		}
		if got := e.st.claimReads.Load(); got != 2 {
			t.Fatalf("claim reads after recovery = %d, want 2", got)
		}
		if calls := e.devs.takeCapCalls(); len(calls) != 0 {
			t.Fatalf("disk refusal after recovery probed clone destination: %v", calls)
		}
		if res := e.resolveHTTP(`{"pool":"both"}`); res.Machine != "machine-b" {
			t.Fatalf("without project restriction machine-b should be runnable: %+v", res)
		}
	})

	t.Run("incompatible runtime and low disk", func(t *testing.T) {
		e := newDiskPrecheckEnv(t, false, map[string][]proto.Launcher{
			"machine-a": {{Name: "claude", Agent: "claude"}},
			"machine-b": {{Name: "agy", Agent: "agy"}},
		})
		rtTodoID := seedCloneableTodo(t, e, "Runtime mismatch todo", "machine-b")
		e.putPool("both", `{
			"member_mode":"explicit","machines":["machine-a","machine-b"],
			"spec":{"runtime":"agy","channel":"native:agy"},"launcher":"agy"}`)
		if code, raw := e.callHTTP(http.MethodPut, "/api/v1/execution/topology", `{
			"project_routes":[{"id":"site","name":"Site","machines":["machine-a"]}]}`); code != http.StatusOK {
			t.Fatalf("save topology: %d %s", code, raw)
		}
		e.devs.mu.Lock()
		e.devs.samples["machine-a"].Disks[1].Free = 10
		e.devs.mu.Unlock()

		res := e.resolveHTTP(`{"pool":"both","project":"site"}`)
		if res.Machine != "machine-a" || res.Verdict.Level != proto.CombinationBlocked || len(res.Verdict.Reasons) == 0 || res.Verdict.Reasons[0].Code != proto.ReasonRuntimeNotReady {
			t.Fatalf("expected machine-a to lack runtime: %+v", res)
		}
		planRes := e.taskPlan([]map[string]any{{
			"title": "Runtime mismatch", "prompt": "Check runtime", "role": "worker",
			"goal": "No widening", "done_when": []string{"Done"},
			"pool": "both", "project": "site", "cwd": "/tmp/app", "todo_id": rtTodoID,
		}})
		if !planRes.IsError || len(planRes.Content) == 0 || strings.Contains(planRes.Content[0].Text, "knowledge base") || strings.Contains(planRes.Content[0].Text, "/data") || strings.Contains(planRes.Content[0].Text, "task_workspace_store_unavailable") {
			t.Fatalf("runtime failure widened project placement or hit wrong error: %+v", planRes)
		}
		if calls := e.devs.takeCapCalls(); len(calls) != 0 {
			t.Fatalf("runtime mismatch probed clone destination: %v", calls)
		}
		if st, ok := e.drainStart(100 * time.Millisecond); ok {
			t.Fatalf("runtime mismatch launched on %+v", st)
		}

		e.devs.mu.Lock()
		e.devs.samples["machine-a"].Disks[1].Free = 9
		e.devs.mu.Unlock()
		planRes2 := e.taskPlan([]map[string]any{{
			"title": "Runtime mismatch + low disk", "prompt": "Check disk", "role": "worker",
			"goal": "No widening", "done_when": []string{"Done"},
			"pool": "both", "project": "site", "cwd": "/tmp/app", "todo_id": rtTodoID,
		}})
		if !planRes2.IsError || len(planRes2.Content) == 0 || !strings.Contains(planRes2.Content[0].Text, "/data") {
			t.Fatalf("expected disk refusal without cloning, got: %+v", planRes2)
		}
		if calls := e.devs.takeCapCalls(); len(calls) != 0 {
			t.Fatalf("low disk + runtime mismatch probed clone destination: %v", calls)
		}
		if st, ok := e.drainStart(100 * time.Millisecond); ok {
			t.Fatalf("low disk + runtime mismatch launched on %+v", st)
		}
	})

	t.Run("transient inventory failure does not widen project placement", func(t *testing.T) {
		e := newDiskPrecheckEnv(t, false, nil)
		invTodoID := seedCloneableTodo(t, e, "Inventory outage todo", "machine-b")
		e.putPool("auto-both", `{"spec":{"runtime":"agy","channel":"native:agy"},"launcher":"agy"}`)
		if code, raw := e.callHTTP(http.MethodPut, "/api/v1/execution/topology", `{
			"project_routes":[{"id":"site","name":"Site","machines":["machine-a"]}]}`); code != http.StatusOK {
			t.Fatalf("save topology: %d %s", code, raw)
		}
		e.hub.inventoryOutages.Store(0)
		e.hub.failInventory.Store(true)
		// Bypass the event-invalidated device cache populated during setup so the outage is exercised live.
		planRes := e.taskPlanWithContext(devicelist.Live(context.Background()), []map[string]any{{
			"title": "Inventory outage", "prompt": "Fail closed", "role": "worker",
			"goal": "No widening on outage", "done_when": []string{"Done"},
			"pool": "auto-both", "project": "site", "cwd": "/tmp/app", "todo_id": invTodoID,
		}})
		if outages := e.hub.inventoryOutages.Load(); outages == 0 {
			t.Fatalf("expected live inventory outage to fire at least once, got 0 (res=%+v)", planRes)
		}
		if !planRes.IsError || len(planRes.Content) == 0 || !strings.Contains(planRes.Content[0].Text, "No computer in execution pool") || strings.Contains(planRes.Content[0].Text, "/data") || strings.Contains(planRes.Content[0].Text, "knowledge base") || strings.Contains(planRes.Content[0].Text, "task_workspace_store_unavailable") {
			t.Fatalf("inventory outage widened project placement or hit wrong error: %+v", planRes)
		}
		if calls := e.devs.takeCapCalls(); len(calls) != 0 {
			t.Fatalf("inventory outage probed clone destination: %v", calls)
		}
		if st, ok := e.drainStart(100 * time.Millisecond); ok {
			t.Fatalf("inventory outage launched on %+v", st)
		}

		// After inventory recovers, machine-a is checked and refused for low disk without cloning onto machine-b.
		e.hub.failInventory.Store(false)
		outagesBeforeRecovery := e.hub.inventoryOutages.Load()
		planRes2 := e.taskPlanWithContext(devicelist.Live(context.Background()), []map[string]any{{
			"title": "Inventory recovered", "prompt": "Disk check", "role": "worker",
			"goal": "Refuse low disk", "done_when": []string{"Done"},
			"pool": "auto-both", "project": "site", "cwd": "/tmp/app", "todo_id": invTodoID,
		}})
		if got := e.hub.inventoryOutages.Load(); got != outagesBeforeRecovery {
			t.Fatalf("unexpected inventory outage after recovery: got %d, want %d", got, outagesBeforeRecovery)
		}
		if !planRes2.IsError || len(planRes2.Content) == 0 || !strings.Contains(planRes2.Content[0].Text, "/data") {
			t.Fatalf("expected disk refusal after inventory recovery without cloning, got: %+v", planRes2)
		}
		if calls := e.devs.takeCapCalls(); len(calls) != 0 {
			t.Fatalf("recovered inventory probed clone destination: %v", calls)
		}
		if st, ok := e.drainStart(100 * time.Millisecond); ok {
			t.Fatalf("recovered inventory cloned onto %+v", st)
		}
	})
}
