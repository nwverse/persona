package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const testGiB = int64(1) << 30

type intTestHub struct {
	mu             sync.Mutex
	devices        []assistant.Device
	sessions       map[string][]proto.Session
	launchers      map[string][]proto.Launcher
	starts         chan string
	lastStart      json.RawMessage
	startCalls     []json.RawMessage
	sessionStarts  []json.RawMessage
	sessionStartCh chan struct{}
	methods        []string
	statHook       func(context.Context, json.RawMessage) (json.RawMessage, error)
	statCalls      int
	statDuration   time.Duration
	repoOrigin     string
	dispatchOn     bool
}

func newIntTestHub() *intTestHub {
	return &intTestHub{
		sessionStartCh: make(chan struct{}, 16),
		devices: []assistant.Device{
			{ID: "hub-box", Name: "Hub", Kind: "local", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "low-disk", Name: "Low Disk", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "healthy-disk", Name: "Healthy Disk", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "offline-box", Name: "Offline", Kind: "remote", Home: "/home/dev"},
		},
		sessions: map[string][]proto.Session{
			"hub-box": {
				{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
				{SessionID: "pub-work", Status: proto.StatusWorking, Cwd: "/work/repo"},
				{SessionID: "priv-space", Status: proto.StatusWorking, Space: "health", Cwd: identity.HealthDir("/home/dev")},
			},
			"low-disk":     {},
			"healthy-disk": {{SessionID: "w1", Status: proto.StatusWorking, Cwd: "/work/repo"}},
		},
		launchers: map[string][]proto.Launcher{
			"hub-box":      {{Name: "fast", Agent: "codex", Source: "persona"}, {Name: "backup", Agent: "claude", Source: "persona"}},
			"low-disk":     {{Name: "fast", Agent: "codex", Source: "persona"}, {Name: "backup", Agent: "claude", Source: "persona"}},
			"healthy-disk": {{Name: "fast", Agent: "codex", Source: "persona"}, {Name: "backup", Agent: "claude", Source: "persona"}},
		},
		starts: make(chan string, 16),
	}
}

func (h *intTestHub) Hello(context.Context) (assistant.Hello, error) {
	hello := assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "hub-box"}}
	if h.dispatchOn {
		on := true
		hello.Agents.Dispatch.Enabled = &on
	}
	return hello, nil
}

func (h *intTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": h.devices, "complete": true})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistant.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": h.launchers[call.Device]})
	case "git.status":
		var req struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(call.Params, &req)
		return json.Marshal(proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: req.Cwd, Origin: h.repoOrigin})
	case "session.create":
		h.lastStart = call.Params
		h.startCalls = append(h.startCalls, call.Params)
		h.starts <- call.Device
		return json.RawMessage(`{"session_id":"worker-1","session":{"session_id":"worker-1"},"ok":true}`), nil
	case "session.start":
		h.lastStart = call.Params
		h.startCalls = append(h.startCalls, call.Params)
		h.sessionStarts = append(h.sessionStarts, call.Params)
		if h.sessionStartCh == nil {
			h.sessionStartCh = make(chan struct{}, 16)
		}
		h.sessionStartCh <- struct{}{}
		h.starts <- call.Device
		return json.RawMessage(`{"session_id":"worker-1","session":{"session_id":"worker-1"},"ok":true}`), nil
	case "fs.stat":
		h.statCalls++
		if h.statHook != nil {
			started := time.Now()
			out, err := h.statHook(ctx, call.Params)
			h.statDuration = time.Since(started)
			return out, err
		}
		var req struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal(call.Params, &req)
		type stat struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		}
		stats := make([]stat, 0, len(req.Paths))
		for _, p := range req.Paths {
			stats = append(stats, stat{Path: p, Kind: "dir"})
		}
		return json.Marshal(map[string]any{"stats": stats})
	case "workspace.resolve":
		var req struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(call.Params, &req)
		return json.RawMessage(fmt.Sprintf(`{"available":true,"cwd":%q}`, req.Path)), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*intTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*intTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*intTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*intTestHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*intTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*intTestHub) Tell(string, any) error                                   { return nil }
func (*intTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

type intTestDevices struct {
	hub       *intTestHub
	mu        sync.Mutex
	machines  map[string]*proto.Machine
	samples   map[string]*proto.MetricSample
	manifests map[string]*proto.MachineCapabilityManifest
	extraIDs  []string
}

var _ assistant.Devices = (*intTestDevices)(nil)

func makeSample(load float64, memTotalGiB, memUsedGiB int64, procs int, disks ...proto.DiskSpace) *proto.MetricSample {
	return &proto.MetricSample{
		T:           time.Now().Unix(),
		Load:        &load,
		MemTotal:    memTotalGiB * testGiB,
		MemUsed:     memUsedGiB * testGiB,
		ClaudeProcs: &procs,
		Disks:       disks,
	}
}

func newIntTestDevices(hub *intTestHub) *intTestDevices {
	return &intTestDevices{
		hub: hub,
		machines: map[string]*proto.Machine{
			"hub-box":      {ID: "hub-box", Name: "Hub", Kind: "local", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB}},
			"low-disk":     {ID: "low-disk", Name: "Low Disk", Kind: "remote", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 16, Memory: 64 * testGiB}},
			"healthy-disk": {ID: "healthy-disk", Name: "Healthy Disk", Kind: "remote", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB}},
			"offline-box":  {ID: "offline-box", Name: "Offline", Kind: "remote", OS: "linux", Error: "secret-internal-ssh-error"},
		},
		samples: map[string]*proto.MetricSample{
			"hub-box":      makeSample(0.5, 32, 16, 1, proto.DiskSpace{Mount: "/", Free: 120 * testGiB, Total: 500 * testGiB}),
			"low-disk":     makeSample(0.2, 64, 16, 0, proto.DiskSpace{Mount: "/workspace", Free: 6 * testGiB, Total: 200 * testGiB}),
			"healthy-disk": makeSample(1.2, 32, 12, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB}),
		},
	}
}

func (*intTestDevices) Hello(json.RawMessage)                  {}
func (*intTestDevices) BusUp()                                 {}
func (*intTestDevices) SetKeep(map[string][]string)            {}
func (*intTestDevices) Event(string, json.RawMessage) bool     { return false }
func (*intTestDevices) Handler(next http.Handler) http.Handler { return next }
func (d *intTestDevices) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.machines[id]
	return ok
}
func (*intTestDevices) Canonical(id string) string { return id }
func (d *intTestDevices) ConnectedNodeIDs() []string {
	ids := []string{"hub-box", "low-disk", "healthy-disk"}
	return append(ids, d.extraIDs...)
}
func (*intTestDevices) ConnectedAt(string) time.Time      { return time.Time{} }
func (*intTestDevices) Watched(string, string) bool       { return false }
func (*intTestDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }
func (*intTestDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (*intTestDevices) UsageAccounts(context.Context) []proto.UsageAccount   { return nil }
func (*intTestDevices) UsageGatewayAccounts() proto.GatewayAccounts          { return proto.GatewayAccounts{} }
func (*intTestDevices) UsageGatewaySourceForURL(string) (string, bool)       { return "", false }
func (*intTestDevices) GatewayRetryAt(string, string, time.Time) time.Time   { return time.Time{} }
func (*intTestDevices) Follow(context.Context, string, string, bool) error   { return nil }
func (*intTestDevices) SetAttention(link.Attention)                          {}
func (*intTestDevices) LinkRang(context.Context, string, time.Duration) bool { return false }
func (*intTestDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (*intTestDevices) HeldRetry(context.Context, string, string) (bool, error)  { return false, nil }
func (*intTestDevices) HeldDelete(context.Context, string, string) (bool, error) { return false, nil }
func (*intTestDevices) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, errors.New("unused")
}
func (d *intTestDevices) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, s := d.machines[id], d.samples[id]
	if m == nil {
		return nil, nil, nil
	}
	cpM := *m
	if s == nil {
		return &cpM, nil, nil
	}
	cpS := *s
	cpS.Disks = slices.Clone(s.Disks)
	return &cpM, &cpS, nil
}
func (d *intTestDevices) CapabilityManifest(id string) (*proto.MachineCapabilityManifest, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.manifests[id]
	if !ok || m == nil {
		return nil, false
	}
	cp := *m
	cp.CLIs = slices.Clone(m.CLIs)
	cp.Repos = slices.Clone(m.Repos)
	return &cp, true
}
func (d *intTestDevices) CapabilityManifestSnapshot() (map[string]string, map[string]proto.MachineCapabilityManifest, map[string]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	online := make(map[string]string, len(d.machines))
	manifests := make(map[string]proto.MachineCapabilityManifest, len(d.manifests))
	supported := make(map[string]bool, len(d.machines))
	for id, m := range d.machines {
		if m != nil && m.Online {
			online[id] = m.Name
		}
		if cm := d.manifests[id]; cm != nil {
			cp := *cm
			cp.CLIs = slices.Clone(cm.CLIs)
			cp.Repos = slices.Clone(cm.Repos)
			manifests[id] = cp
			supported[id] = true
		}
	}
	return online, manifests, supported
}
func (d *intTestDevices) Shown(id string) (devices.Shown, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m, ok := d.machines[id]; ok {
		return devices.Shown{Listed: m.Online}, true
	}
	return devices.Shown{}, false
}
func (d *intTestDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]devices.Summary, 0, len(d.machines))
	for _, id := range []string{"hub-box", "low-disk", "healthy-disk", "offline-box"} {
		if m, ok := d.machines[id]; ok {
			out = append(out, devices.Summary{ID: m.ID, Name: m.Name, Home: "/home/dev", Online: m.Online, Reachable: m.Online})
		}
	}
	for _, id := range d.extraIDs {
		m := d.machines[id]
		if m == nil {
			continue
		}
		home := "/home/dev"
		for _, dev := range d.hub.devices {
			if dev.ID == id && dev.Home != "" {
				home = dev.Home
				break
			}
		}
		out = append(out, devices.Summary{ID: m.ID, Name: m.Name, Home: home, Online: m.Online, Reachable: m.Online})
	}
	return out
}
func (d *intTestDevices) Summary(id string) (devices.Summary, bool) {
	for _, s := range d.List() {
		if s.ID == id {
			return s, true
		}
	}
	return devices.Summary{}, false
}
func (d *intTestDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	rows, ok := d.hub.sessions[id]
	return slices.Clone(rows), ok
}
func (d *intTestDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return append(dst, rows...), ok
}
func (d *intTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	out := rows[:0]
	for i := range rows {
		if keep(&rows[i]) {
			out = append(out, rows[i])
		}
	}
	return out, ok
}
func (d *intTestDevices) Session(id, session string) (proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	if _, known := d.hub.sessions[id]; known && d.hub.dispatchOn && session == "caller-1" {
		return proto.Session{MachineID: id, SessionID: session, Agent: "codex", Status: proto.StatusWorking, Cwd: "/work/repo", PermissionMode: "default"}, true
	}
	for _, row := range d.hub.sessions[id] {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *intTestDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}
func (d *intTestDevices) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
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

type intMemStore struct {
	*platformtest.MemStore
	mu             sync.Mutex
	plans          map[string]db.TaskPlanRow
	placements     []db.PlacementRow
	planUpdated    chan db.TaskPlanRow
	placementAdded chan struct{}
}

// This fixture stores no feed history. An unavailable feed would hide even a
// public task from the scheduler and race its lease with immediate fallback.
func (*intMemStore) FeedConversations(context.Context, []string, []string) (map[string][]string, error) {
	return map[string][]string{}, nil
}

func (st *intMemStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.plans == nil {
		st.plans = map[string]db.TaskPlanRow{}
	}
	p.Tasks = slices.Clone(p.Tasks)
	st.plans[p.ID] = p
	return nil
}
func (st *intMemStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	p, ok := st.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	p.Tasks = slices.Clone(p.Tasks)
	return &p, nil
}
func (st *intMemStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := st.plans[id]; ok {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}
func (st *intMemStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range st.plans {
		if p.Conversation == conversation {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}
func (st *intMemStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	p, ok := st.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State = to
	p.Tasks = slices.Clone(tasks)
	p.UpdatedAt = at
	st.plans[id] = p
	if st.planUpdated != nil {
		select {
		case st.planUpdated <- p:
		default:
		}
	}
	return true, nil
}
func (st *intMemStore) TaskPlansQueued(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range st.plans {
		if p.UpdatedAt.IsZero() || !p.UpdatedAt.Before(since) {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}
func (st *intMemStore) PutPlacement(_ context.Context, row db.PlacementRow) error {
	st.mu.Lock()
	st.placements = append(st.placements, row)
	ch := st.placementAdded
	st.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

func newIntegrationService(t *testing.T, adm map[string]any, health ...models.LauncherHealth) (*assistant.Service, *intTestHub, *intTestDevices, *intMemStore) {
	t.Helper()
	return newIntegrationServiceSeeded(t, adm, nil, health...)
}

func newIntegrationServiceSeeded(t *testing.T, adm map[string]any, seed func(*intMemStore), health ...models.LauncherHealth) (*assistant.Service, *intTestHub, *intTestDevices, *intMemStore) {
	t.Helper()
	ctx := context.Background()
	st := &intMemStore{
		MemStore:       &platformtest.MemStore{},
		planUpdated:    make(chan db.TaskPlanRow, 16),
		placementAdded: make(chan struct{}, 1),
	}
	if len(health) > 0 {
		if err := st.PutSetting(ctx, models.LaunchersHealthKey, models.HealthStore{Records: health}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":           "hub-box",
		"main":                 "main-sess",
		"orchestration_policy": "autonomous",
		// The standard prompt profile, whose snapshot lists the model profile's tiers (the direct one leaves them to tools).
		"prompt_direct": false,
	}); err != nil {
		t.Fatal(err)
	}
	if adm != nil {
		if err := st.PutSetting(ctx, "assistant.admission", adm); err != nil {
			t.Fatal(err)
		}
	}
	if seed != nil {
		seed(st)
	}
	hub := newIntTestHub()
	devs := newIntTestDevices(hub)
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	return svc, hub, devs, st
}

func TestMachineResourcesAndMachinesListExposeRankedRecommendations(t *testing.T) {
	svc, _, _, _ := newIntegrationService(t, map[string]any{"enabled": true})
	ctx := context.Background()

	// 1. Read-only HTTP endpoint GET /api/v1/assistant/machine-resources (extension token privacy verified).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil)
	req.Header.Set(assistant.RoleHeader, "extension")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("machine-resources status = %d body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leak := range []string{"secret-internal-ssh-error", "priv-space", "pub-work"} {
		if strings.Contains(body, leak) {
			t.Fatalf("machine-resources leaked %q: %s", leak, body)
		}
	}
	var resp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Recommendations) != 4 {
		t.Fatalf("recommendations len = %d, want 4: %+v", len(resp.Recommendations), resp.Recommendations)
	}
	// Healthy-disk hosts must rank ahead of low-disk host despite low-disk having 48 GiB free RAM.
	if !resp.Recommendations[0].Eligible || resp.Recommendations[0].Rank != 1 || resp.Recommendations[0].MachineID == "low-disk" {
		t.Fatalf("rank 1 = %+v, low-disk must not beat healthy-disk hosts", resp.Recommendations[0])
	}
	if resp.Recommendations[2].MachineID != "low-disk" || !resp.Recommendations[2].Eligible || resp.Recommendations[2].Rank != 3 {
		t.Fatalf("rank 3 = %+v, want low-disk", resp.Recommendations[2])
	}
	// Extension token must exclude private space session on hub-box (working_agents = 1, not 2).
	for _, r := range resp.Recommendations {
		if r.MachineID == "hub-box" {
			if r.Headroom == nil || r.Headroom.WorkingAgents == nil || *r.Headroom.WorkingAgents != 1 {
				t.Fatalf("hub-box extension headroom leaked space session: %+v", r.Headroom)
			}
		}
	}
	last := resp.Recommendations[3]
	if last.MachineID != "offline-box" || last.Eligible || len(last.Exclusions) != 1 || last.Exclusions[0].Key != "offline" {
		t.Fatalf("offline exclusion = %+v", last)
	}

	// 2. machines_list MCP tool returns the same ranked recommendations contract.
	res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "machines_list",
		Arguments: json.RawMessage(`{}`),
	})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("machines_list failed: %+v", res)
	}
	var toolResp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &toolResp); err != nil {
		t.Fatalf("decode machines_list: %v (%s)", err, res.Content[0].Text)
	}
	if len(toolResp.Recommendations) != 4 || toolResp.Recommendations[0].MachineID == "low-disk" {
		t.Fatalf("machines_list recommendations = %+v", toolResp.Recommendations)
	}
	if !strings.Contains(toolResp.Recommendations[0].Summary, "free RAM") || !strings.Contains(toolResp.Recommendations[0].Summary, "free disk") {
		t.Fatalf("machines_list rank 1 summary missing headroom metrics: %q", toolResp.Recommendations[0].Summary)
	}
}

func TestMachineResourcesProcessLimitExcludesPrivateSpaceCount(t *testing.T) {
	// Configure a process limit of 2 on a host running 1 public session + 2 private-space sessions (total = 3).
	// Total count (3) is distinct from both the public working count (1) and the configured limit (2).
	svc, hub, _, _ := newIntegrationService(t, map[string]any{
		"enabled":              true,
		"max_claude_procs":     2,
		"hub_max_claude_procs": 2,
	})
	hub.mu.Lock()
	hub.sessions["hub-box"] = append(hub.sessions["hub-box"], proto.Session{
		SessionID: "priv-space-2",
		Status:    proto.StatusWorking,
		Space:     "health",
		Cwd:       identity.HealthDir("/home/dev"),
	})
	hub.mu.Unlock()
	// Deliver the fleet session snapshot so s.workingSessions("hub-box") reports all 3 working sessions
	// (1 public + 2 private-space), triggering admission_procs against the limit of 2 even though
	// the node's raw metric sample only reports 1 claude process.
	svc.FleetUp(context.Background())
	svc.NodeEvent("hub-box", "sessions.changed", nil)

	findRec := func(t *testing.T, recs []assistantwire.MachinePlacementRecommendation, id string) assistantwire.MachinePlacementRecommendation {
		t.Helper()
		for _, r := range recs {
			if string(r.MachineID) == id {
				return r
			}
		}
		t.Fatalf("machine %q missing from recommendations: %+v", id, recs)
		return assistantwire.MachinePlacementRecommendation{}
	}
	findExclusion := func(t *testing.T, exs []assistantwire.MachinePlacementExclusion, key string) assistantwire.MachinePlacementExclusion {
		t.Helper()
		for _, ex := range exs {
			if ex.Key == key {
				return ex
			}
		}
		t.Fatalf("exclusion %q missing from %+v", key, exs)
		return assistantwire.MachinePlacementExclusion{}
	}

	// 1. Extension and scoped tokens (excludeSpaces=true): hard admission still marks hub-box ineligible,
	// while working_agents, exclusion text, summary, and args.count never expose the unpruned global count (3).
	for _, role := range []string{"extension", "scoped"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil)
		req.Header.Set(assistant.RoleHeader, role)
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("role=%s status=%d body=%s", role, rec.Code, rec.Body.String())
		}
		var resp struct {
			Machines        []assistantwire.MachineResourceSummary         `json:"machines"`
			Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("role=%s decode: %v", role, err)
		}
		for _, m := range resp.Machines {
			if m.ID == "hub-box" {
				if m.WorkingAgents == nil || *m.WorkingAgents != 1 {
					t.Fatalf("role=%s hub-box summary working_agents = %v, want 1", role, m.WorkingAgents)
				}
			}
		}
		hubRec := findRec(t, resp.Recommendations, "hub-box")
		if hubRec.Eligible || hubRec.Rank != 0 {
			t.Fatalf("role=%s hub-box must remain ineligible under process cap: %+v", role, hubRec)
		}
		if hubRec.Headroom == nil || hubRec.Headroom.WorkingAgents == nil || *hubRec.Headroom.WorkingAgents != 1 {
			t.Fatalf("role=%s hub-box headroom leaked private sessions: %+v", role, hubRec.Headroom)
		}
		ex := findExclusion(t, hubRec.Exclusions, "assistant-tasks.admission_procs")
		if ex.Args == nil || ex.Args.Count != nil || ex.Args.Limit != "2" {
			t.Fatalf("role=%s admission_procs args = %+v, want nil count and limit 2", role, ex.Args)
		}
		if strings.Contains(ex.Reason, "3") || strings.Contains(hubRec.Summary, "3") {
			t.Fatalf("role=%s leaked global working count 3: reason=%q summary=%q", role, ex.Reason, hubRec.Summary)
		}
		if !strings.Contains(ex.Reason, "2") || strings.Contains(ex.Reason, "{") {
			t.Fatalf("role=%s unexpected admission_procs reason: %q", role, ex.Reason)
		}
	}

	// 2. Owner HTTP request and machines_list MCP tool (excludeSpaces=false) retain the full global count (3).
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner machine-resources status=%d body=%s", rec.Code, rec.Body.String())
	}
	var ownerResp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ownerResp); err != nil {
		t.Fatal(err)
	}
	ownerHub := findRec(t, ownerResp.Recommendations, "hub-box")
	if ownerHub.Eligible {
		t.Fatalf("owner hub-box should be ineligible: %+v", ownerHub)
	}
	if ownerHub.Headroom == nil || ownerHub.Headroom.WorkingAgents == nil || *ownerHub.Headroom.WorkingAgents != 3 {
		t.Fatalf("owner hub-box headroom working_agents = %+v, want 3", ownerHub.Headroom)
	}
	ownerEx := findExclusion(t, ownerHub.Exclusions, "assistant-tasks.admission_procs")
	if ownerEx.Args == nil || ownerEx.Args.Count == nil || *ownerEx.Args.Count != 3 || ownerEx.Args.Limit != "2" {
		t.Fatalf("owner admission_procs args = %+v, want count=3 limit=2", ownerEx.Args)
	}
	if !strings.Contains(ownerEx.Reason, "3") || !strings.Contains(ownerEx.Reason, "2") {
		t.Fatalf("owner admission_procs reason = %q, want count 3 and limit 2", ownerEx.Reason)
	}

	res := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "machines_list",
		Arguments: json.RawMessage(`{}`),
	})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("machines_list failed: %+v", res)
	}
	var toolResp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &toolResp); err != nil {
		t.Fatal(err)
	}
	toolHub := findRec(t, toolResp.Recommendations, "hub-box")
	toolEx := findExclusion(t, toolHub.Exclusions, "assistant-tasks.admission_procs")
	if toolHub.Eligible || toolEx.Args == nil || toolEx.Args.Count == nil || *toolEx.Args.Count != 3 || toolEx.Args.Limit != "2" {
		t.Fatalf("machines_list hub-box exclusion = %+v (eligible=%v), want ineligible count=3 limit=2", toolEx, toolHub.Eligible)
	}
}

func TestAdmissionProcsWorkingSessionsMainChatAttributionAndRedaction(t *testing.T) {
	// 1. Reproduce #53245: max_claude_procs=1 on hub-box while main chat is working blocks a non-Claude (Codex)
	// start, must report working sessions (not Claude processes), name the main chat, warn about limit=1 during
	// a main-chat reply, and log the occupying session in admission: refused.
	st := &intMemStore{
		MemStore:       &platformtest.MemStore{},
		planUpdated:    make(chan db.TaskPlanRow, 16),
		placementAdded: make(chan struct{}, 1),
	}
	if err := st.PutSetting(context.Background(), "assistant.admission", map[string]any{
		"enabled":              true,
		"hub_max_claude_procs": 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(context.Background(), "assistant", map[string]any{
		"machine_id":           "hub-box",
		"main":                 "main-sess",
		"orchestration_policy": "autonomous",
	}); err != nil {
		t.Fatal(err)
	}
	hub := newIntTestHub()
	hub.sessions["hub-box"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Status: proto.StatusWorking, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
	}
	devs := newIntTestDevices(hub)
	var logMu sync.Mutex
	var logs []string
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	})
	svc.FleetUp(context.Background())
	svc.NodeEvent("hub-box", "sessions.changed", nil)

	startRes := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "agent_start",
		Arguments: json.RawMessage(`{"machine":"hub-box","cwd":"/work/repo","prompt":"Check build","launcher":"fast"}`),
	})
	if !startRes.IsError || len(startRes.Content) == 0 {
		t.Fatalf("expected agent_start refusal while main chat occupies 1/1 slot, got %+v", startRes)
	}
	msg := startRes.Content[0].Text
	if strings.Contains(strings.ToLower(msg), "claude process") {
		t.Fatalf("working-session refusal must not claim claude processes: %q", msg)
	}
	if !strings.Contains(strings.ToLower(msg), "working session") {
		t.Fatalf("working-session refusal must mention working session: %q", msg)
	}
	if !strings.Contains(strings.ToLower(msg), "main chat") {
		t.Fatalf("working-session refusal must identify main chat occupant: %q", msg)
	}
	if !strings.Contains(strings.ToLower(msg), "limit of 1") {
		t.Fatalf("working-session refusal at limit=1 must warn about main-chat reply: %q", msg)
	}

	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joinedLogs, "admission: refused:") || !strings.Contains(joinedLogs, "source:working_sessions") || !strings.Contains(joinedLogs, "includes_main:true") || !strings.Contains(joinedLogs, "main_session:main-sess") {
		t.Fatalf("admission: refused log missing working-session attribution: %s", joinedLogs)
	}

	// Once main chat finishes replying, the same Codex start passes admission.
	hub.mu.Lock()
	hub.sessions["hub-box"][0].Status = proto.StatusIdle
	hub.mu.Unlock()
	svc.NodeEvent("hub-box", "sessions.changed", nil)
	okRes := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "agent_start",
		Arguments: json.RawMessage(`{"machine":"hub-box","cwd":"/work/repo","prompt":"Check build","launcher":"fast"}`),
	})
	if okRes.IsError {
		t.Fatalf("expected agent_start to pass after main chat became idle, got %+v", okRes)
	}

	// 2. Scoped/extension privacy redaction: private-space session titles must appear in owner view
	// and NEVER leak to extension or scoped callers across machine-resources or placement/recommend.
	svcPriv, hubPriv, _, _ := newIntegrationService(t, map[string]any{
		"enabled":              true,
		"hub_max_claude_procs": 2,
	})
	hubPriv.mu.Lock()
	hubPriv.sessions["hub-box"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		{SessionID: "pub-work", Status: proto.StatusWorking, Title: "Public Repo Audit", Cwd: "/work/repo"},
		{SessionID: "priv-space-1", Status: proto.StatusWorking, Title: "Private Cardiology Notes", Space: "health", Cwd: identity.HealthDir("/home/dev")},
		{SessionID: "priv-space-2", Status: proto.StatusWorking, Title: "Private Lab Results", Space: "health", Cwd: identity.HealthDir("/home/dev")},
	}
	hubPriv.mu.Unlock()
	svcPriv.FleetUp(context.Background())
	svcPriv.NodeEvent("hub-box", "sessions.changed", nil)

	// Owner sees working-session wording and occupying titles.
	ownerRec := httptest.NewRecorder()
	svcPriv.ServeHTTP(ownerRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil))
	if ownerRec.Code != http.StatusOK {
		t.Fatalf("owner machine-resources status=%d body=%s", ownerRec.Code, ownerRec.Body.String())
	}
	var ownerResp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal(ownerRec.Body.Bytes(), &ownerResp); err != nil {
		t.Fatal(err)
	}
	var ownerHub assistantwire.MachinePlacementRecommendation
	for _, r := range ownerResp.Recommendations {
		if r.MachineID == "hub-box" {
			ownerHub = r
		}
	}
	if ownerHub.Eligible || len(ownerHub.Exclusions) == 0 {
		t.Fatalf("owner hub-box should be ineligible: %+v", ownerHub)
	}
	if strings.Contains(strings.ToLower(ownerHub.Summary), "claude process") || !strings.Contains(strings.ToLower(ownerHub.Summary), "working session") {
		t.Fatalf("owner summary should report working sessions: %q", ownerHub.Summary)
	}
	if !strings.Contains(ownerHub.Summary, "Public Repo Audit") || !strings.Contains(ownerHub.Summary, "2 private space sessions") {
		t.Fatalf("owner summary should list public session and opaque private-space count: %q", ownerHub.Summary)
	}
	for _, secret := range []string{"Private Cardiology Notes", "Private Lab Results", "priv-space-1", "priv-space-2"} {
		if strings.Contains(ownerHub.Summary, secret) {
			t.Fatalf("owner summary must not leak private-space title/id %q: %q", secret, ownerHub.Summary)
		}
	}

	// Extension and scoped callers must never see private titles, public titles, private-space count, or global count 3.
	for _, role := range []string{"extension", "scoped"} {
		for _, ep := range []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodGet, "/api/v1/assistant/machine-resources", ""},
			{http.MethodPost, "/api/v1/assistant/placement/recommend", `{}`},
		} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
			req.Header.Set(assistant.RoleHeader, role)
			svcPriv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("role=%s %s status=%d body=%s", role, ep.path, rec.Code, rec.Body.String())
			}
			raw := rec.Body.String()
			for _, forbidden := range []string{"Private Cardiology Notes", "Private Lab Results", "priv-space-1", "priv-space-2", "Public Repo Audit", "private space", "claude process"} {
				if strings.Contains(strings.ToLower(raw), strings.ToLower(forbidden)) {
					t.Fatalf("role=%s %s leaked %q in body: %s", role, ep.path, forbidden, raw)
				}
			}
			var resp struct {
				Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("role=%s %s decode: %v", role, ep.path, err)
			}
			var hubRec assistantwire.MachinePlacementRecommendation
			for _, r := range resp.Recommendations {
				if r.MachineID == "hub-box" {
					hubRec = r
				}
			}
			if hubRec.Eligible {
				t.Fatalf("role=%s %s hub-box should stay ineligible: %+v", role, ep.path, hubRec)
			}
			var ex assistantwire.MachinePlacementExclusion
			for _, e := range hubRec.Exclusions {
				if e.Key == "assistant-tasks.admission_procs" {
					ex = e
				}
			}
			if ex.Key != "assistant-tasks.admission_procs" || ex.Args == nil || ex.Args.Count != nil || ex.Args.Limit != "2" {
				t.Fatalf("role=%s %s exclusion = %+v, want key=admission_procs count=nil limit=2", role, ep.path, ex)
			}
			if strings.Contains(ex.Reason, "3") || !strings.Contains(strings.ToLower(ex.Reason), "working session") {
				t.Fatalf("role=%s %s unexpected scoped reason: %q", role, ep.path, ex.Reason)
			}
		}
	}
}

func placementRoleRequest(svc *assistant.Service, method, path, body, role string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, role)
	if role == "extension" {
		req.Header.Set(assistant.ExtensionHeader, "sched-ext")
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func TestPendingPlacementRedactsAdmissionProcsForExtensions(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true, "hub_max_claude_procs": 1})
	hub.mu.Lock()
	hub.sessions["hub-box"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Status: proto.StatusWorking, Cwd: "/home/dev/.persona/assistant"},
		{SessionID: "priv-untitled-id", Status: proto.StatusWorking, Space: "health", Cwd: identity.HealthDir("/home/dev")},
		{SessionID: "priv-2", Status: proto.StatusWorking, Title: "Private Lab Results", Space: "health", Cwd: identity.HealthDir("/home/dev")},
	}
	hub.mu.Unlock()
	svc.FleetUp(context.Background())
	svc.NodeEvent("hub-box", "sessions.changed", nil)

	res := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "task_plan",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Plain public task","prompt":"Run checks","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"x","user_requested":true,"why":"y","placement_constraints":{"candidate_machines":["hub-box"]}}]}`),
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}

	// Wait until automatic fallback records at least one requeue update on the plan without fixed sleeps.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	requeued := false
	for !requeued {
		select {
		case p := <-st.planUpdated:
			if strings.Contains(string(p.Tasks), `"version":2`) || strings.Contains(string(p.Tasks), `"last_reason"`) {
				requeued = true
			}
		case <-deadline.C:
			t.Fatal("timed out waiting for fallback requeue update")
		}
	}

	for _, role := range []string{"extension", "scoped"} {
		rec := placementRoleRequest(svc, http.MethodGet, "/api/v1/assistant/placement/pending", "", role)
		body := rec.Body.String()
		for _, forbidden := range []string{"main chat", "main-sess", "priv-untitled-id", "Private Lab Results", "3 working", "private space"} {
			if strings.Contains(strings.ToLower(body), strings.ToLower(forbidden)) {
				t.Fatalf("GET /placement/pending role=%s leaked %q: %s", role, forbidden, body)
			}
		}
	}

	// Persisted plan must never retain private-space titles or IDs.
	st.mu.Lock()
	for _, p := range st.plans {
		raw := string(p.Tasks)
		for _, secret := range []string{"Private Lab Results", "priv-untitled-id"} {
			if strings.Contains(raw, secret) {
				st.mu.Unlock()
				t.Fatalf("persisted plan leaked private-space secret %q: %s", secret, raw)
			}
		}
	}
	st.mu.Unlock()

	// Simulate a pre-upgrade persisted DB row containing an unredacted last_reason (no scoped_last_reason).
	// Extension reads must still omit last_reason on read, while owner full reads retain it.
	const legacyReason = "Hub: 3 working sessions are already active, at the limit of 1. Active: main chat, Private Lab Results."
	legacyRows := 0
	st.mu.Lock()
	for id, p := range st.plans {
		var tasks []map[string]any
		if err := json.Unmarshal(p.Tasks, &tasks); err != nil {
			st.mu.Unlock()
			t.Fatal(err)
		}
		for i := range tasks {
			q, _ := tasks[i]["queue"].(map[string]any)
			pw, _ := q["placement_wait"].(map[string]any)
			if pw != nil {
				pw["last_reason"] = legacyReason
				delete(pw, "scoped_last_reason")
				legacyRows++
			}
		}
		raw, err := json.Marshal(tasks)
		if err != nil {
			st.mu.Unlock()
			t.Fatal(err)
		}
		p.Tasks = raw
		st.plans[id] = p
	}
	st.mu.Unlock()
	if legacyRows != 1 {
		t.Fatalf("rewrote %d stored placement waits, want the pending task's", legacyRows)
	}

	extRec := placementRoleRequest(svc, http.MethodGet, "/api/v1/assistant/placement/pending", "", "extension")
	if extRec.Code != http.StatusOK || !strings.Contains(extRec.Body.String(), `"todo_id"`) {
		t.Fatalf("extension pending status=%d body=%s, want pending task listed", extRec.Code, extRec.Body.String())
	}
	if strings.Contains(extRec.Body.String(), "Private Lab Results") || strings.Contains(extRec.Body.String(), "main chat") || strings.Contains(extRec.Body.String(), "3 working") {
		t.Fatalf("extension GET /placement/pending leaked legacy persisted last_reason: %s", extRec.Body.String())
	}
	ownerRec := placementRoleRequest(svc, http.MethodGet, "/api/v1/assistant/placement/pending", "", "full")
	if ownerRec.Code != http.StatusOK || !strings.Contains(ownerRec.Body.String(), legacyReason) {
		t.Fatalf("owner GET /placement/pending status=%d body=%s, want the rewritten last_reason", ownerRec.Code, ownerRec.Body.String())
	}
}

func TestMainToolsAndLogsHidePrivateSpaceAndPublicTitles(t *testing.T) {
	const (
		privateSecret = "Private Cardiology Notes"
		publicTitle   = "Public Repo Secret Title"
	)
	ctx := context.Background()
	st := &intMemStore{
		MemStore:       &platformtest.MemStore{},
		planUpdated:    make(chan db.TaskPlanRow, 16),
		placementAdded: make(chan struct{}, 1),
	}
	if err := st.PutSetting(ctx, "assistant.admission", map[string]any{"enabled": true, "hub_max_claude_procs": 2}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "hub-box", "main": "main-sess", "orchestration_policy": "autonomous"}); err != nil {
		t.Fatal(err)
	}
	hub := newIntTestHub()
	hub.sessions["hub-box"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		{SessionID: "pub-1", Status: proto.StatusWorking, Title: publicTitle, Cwd: "/work/repo"},
		{SessionID: "priv-1", Status: proto.StatusWorking, Title: privateSecret, Space: "health", Cwd: identity.HealthDir("/home/dev")},
	}
	var mu sync.Mutex
	var logs strings.Builder
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: newIntTestDevices(hub),
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			fmt.Fprintf(&logs, format+"\n", args...)
		},
	})
	svc.FleetUp(ctx)
	svc.NodeEvent("hub-box", "sessions.changed", nil)

	for _, call := range [][2]string{
		{"agents_list", `{}`},
		{"machines_list", `{}`},
		{"agent_start", `{"machine":"hub-box","cwd":"/work/repo","prompt":"Check build","launcher":"fast"}`},
	} {
		r := svc.Tool(ctx, assistant.ToolCall{MachineID: "hub-box", SessionID: "main-sess", Name: call[0], Arguments: json.RawMessage(call[1])})
		text := ""
		if len(r.Content) > 0 {
			text = r.Content[0].Text
		}
		if strings.Contains(text, privateSecret) || strings.Contains(text, "priv-1") {
			t.Fatalf("main tool %s leaked private-space secret: %s", call[0], text)
		}
		if call[0] == "agent_start" {
			if !strings.Contains(text, "1 private space session") || !strings.Contains(text, publicTitle) {
				t.Fatalf("agent_start should show generic private-space label and public title, got: %s", text)
			}
		}
	}

	mu.Lock()
	logOut := logs.String()
	mu.Unlock()
	if strings.Contains(logOut, privateSecret) || strings.Contains(logOut, "priv-1") {
		t.Fatalf("hub logs leaked private-space title/id: %s", logOut)
	}
	if strings.Contains(logOut, publicTitle) {
		t.Fatalf("hub logs must not write session titles: %s", logOut)
	}
	if !strings.Contains(logOut, "session_ids:[pub-1]") || !strings.Contains(logOut, "private_sessions:1") {
		t.Fatalf("hub logs missing structured non-private IDs / private count: %s", logOut)
	}
}

func TestExtensionPlacementAssignRedactsAdmissionProcs(t *testing.T) {
	svc, hub, _, _ := newIntegrationService(t, map[string]any{"enabled": true, "hub_max_claude_procs": 2})
	hub.mu.Lock()
	hub.sessions["hub-box"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/dev/.persona/assistant"},
		{SessionID: "priv-1", Status: proto.StatusWorking, Title: "Private Cardiology Notes", Space: "health", Cwd: identity.HealthDir("/home/dev")},
		{SessionID: "priv-2", Status: proto.StatusWorking, Title: "Private Lab Results", Space: "health", Cwd: identity.HealthDir("/home/dev")},
	}
	hub.mu.Unlock()
	svc.FleetUp(context.Background())
	svc.NodeEvent("hub-box", "sessions.changed", nil)

	// Activate extension lease so task_plan enters pending placement queue.
	_ = placementRoleRequest(svc, http.MethodGet, "/api/v1/assistant/placement/pending", "", "extension")
	res := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "task_plan",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Plain public task","prompt":"Run checks","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"x","user_requested":true,"why":"y","placement_constraints":{"candidate_machines":["hub-box"]}}]}`),
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}

	var pending struct {
		Tasks []assistantwire.PlacementPendingTask `json:"tasks"`
	}
	if err := json.Unmarshal(placementRoleRequest(svc, http.MethodGet, "/api/v1/assistant/placement/pending", "", "extension").Body.Bytes(), &pending); err != nil {
		t.Fatal(err)
	}
	if len(pending.Tasks) != 1 {
		t.Fatalf("pending tasks = %+v, want 1", pending.Tasks)
	}
	assignPath := "/api/v1/assistant/placement/" + string(pending.Tasks[0].TodoID) + "/assign"

	extAssign := placementRoleRequest(svc, http.MethodPost, assignPath, `{"machine":"hub-box","version":1}`, "extension")
	if extAssign.Code != http.StatusUnprocessableEntity {
		t.Fatalf("extension assign status=%d body=%s, want 422", extAssign.Code, extAssign.Body.String())
	}
	extBody := extAssign.Body.String()
	if !strings.Contains(strings.ToLower(extBody), "working sessions are already at their limit of 2") {
		t.Fatalf("extension assign body should use redacted working-session copy: %s", extBody)
	}
	for _, forbidden := range []string{"Private Cardiology Notes", "Private Lab Results", "priv-1", "priv-2", "private space", "2 working"} {
		if strings.Contains(strings.ToLower(extBody), strings.ToLower(forbidden)) {
			t.Fatalf("extension assign leaked %q: %s", forbidden, extBody)
		}
	}

	ownerAssign := placementRoleRequest(svc, http.MethodPost, assignPath, `{"machine":"hub-box","version":1}`, "full")
	if ownerAssign.Code != http.StatusUnprocessableEntity {
		t.Fatalf("owner assign status=%d body=%s, want 422", ownerAssign.Code, ownerAssign.Body.String())
	}
	ownerBody := ownerAssign.Body.String()
	if !strings.Contains(ownerBody, "2 private space sessions") {
		t.Fatalf("owner assign should report opaque private-space aggregate: %s", ownerBody)
	}
	for _, secret := range []string{"Private Cardiology Notes", "Private Lab Results", "priv-1", "priv-2"} {
		if strings.Contains(ownerBody, secret) {
			t.Fatalf("owner assign must not leak private-space title/id %q: %s", secret, ownerBody)
		}
	}
}

func TestAutomaticPlacementPrefersHealthyDiskAndRecordsConcreteReason(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
	ctx := context.Background()

	// Dispatch without explicit machine so automatic placement chooses between low-disk (48 GiB RAM, 6 GiB disk)
	// and healthy-disk (20 GiB RAM, 240 GiB disk).
	res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "task_plan",
		Arguments: json.RawMessage(`{
			"tasks":[{
				"title":"Disk-aware automatic placement",
				"prompt":"Run build and tests",
				"cwd":"/home/dev/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Verify disk-aware auto placement",
				"user_requested":true,
				"why":"Test disk-aware placement"
			}]
		}`),
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
	select {
	case picked := <-hub.starts:
		if picked != "healthy-disk" {
			t.Fatalf("auto placement picked %q, want healthy-disk", picked)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for automatic placement start")
	}

	// Verify persisted placement decision carries concrete headroom metrics and reason (not static "kernel fallback: lowest load").
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	var found bool
	for !found {
		st.mu.Lock()
		rows := slices.Clone(st.placements)
		st.mu.Unlock()
		for _, row := range rows {
			var dec struct {
				ReasonKey string                                  `json:"reason_key"`
				Reason    string                                  `json:"reason"`
				Headroom  *assistantwire.MachinePlacementHeadroom `json:"headroom"`
			}
			if json.Unmarshal(row.Decision, &dec) == nil && dec.ReasonKey == "fallback_recommend" {
				found = true
				if strings.Contains(dec.Reason, "kernel fallback: lowest load") {
					t.Fatalf("placement still uses generic static fallback string: %q", dec.Reason)
				}
				if !strings.Contains(dec.Reason, "20.0 GiB") || !strings.Contains(dec.Reason, "240.0 GiB") {
					t.Fatalf("placement reason missing concrete memory/disk headroom: %q", dec.Reason)
				}
				if dec.Headroom == nil || dec.Headroom.MemoryAvailableBytes == nil || dec.Headroom.DiskFreeBytes == nil {
					t.Fatalf("placement missing structured headroom: %+v", dec.Headroom)
				}
				break
			}
		}
		if found {
			break
		}
		select {
		case <-st.placementAdded:
		case <-timer.C:
			t.Fatal("no persisted fallback_recommend placement record found")
		}
	}
}

func dispatchNodeResult(t *testing.T, svc *assistant.Service, machine, session, args string) proto.ToolResult {
	t.Helper()
	proof := proto.SourcePermission{At: time.Now().UTC(), Session: session, Generation: "test-caller", Class: "prompting", Digest: proto.SourceCallDigest("dispatch_start", json.RawMessage(args))}
	raw, err := json.Marshal(map[string]any{"session_id": session, "name": "dispatch_start", "args": json.RawMessage(args), "source_permission": proof})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := svc.NodeRequest(t.Context(), machine, "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("dispatch node request handled=%v err=%v", handled, err)
	}
	result, ok := out.(proto.ToolResult)
	if !ok {
		t.Fatalf("dispatch result type %T", out)
	}
	return result
}

func TestDispatchStartAutoPlacementContracts(t *testing.T) {
	t.Run("invalid constraints", func(t *testing.T) {
		svc, hub, _, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		res := dispatchNodeResult(t, svc, "hub-box", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"os":"plan9"}}`)
		if !res.IsError || !strings.Contains(fmt.Sprint(res), "placement_constraints.os") {
			t.Fatalf("invalid constraints result = %+v", res)
		}
	})

	t.Run("unknown caller", func(t *testing.T) {
		svc, hub, _, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		res := dispatchNodeResult(t, svc, "missing", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose"}`)
		if !res.IsError {
			t.Fatalf("unknown caller result = %+v", res)
		}
	})

	t.Run("workload reaches slot admission", func(t *testing.T) {
		for _, tc := range []struct {
			workload string
			refuse   bool
		}{{"light", false}, {"heavy", true}} {
			t.Run(tc.workload, func(t *testing.T) {
				svc, hub, devs, _ := newIntegrationService(t, map[string]any{"enabled": true, "dynamic_slots": "on"})
				hub.dispatchOn = true
				devs.samples["healthy-disk"] = makeSample(1.2, 32, 25, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
				args := fmt.Sprintf(`{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"candidate_machines":["healthy-disk"],"workload":%q}}`, tc.workload)
				res := dispatchNodeResult(t, svc, "hub-box", "caller-1", args)
				if tc.refuse {
					if !res.IsError || !strings.Contains(fmt.Sprint(res), "no available computer") {
						t.Fatalf("heavy workload result = %+v", res)
					}
					return
				}
				if res.IsError {
					t.Fatalf("light workload failed: %+v", res)
				}
				select {
				case picked := <-hub.starts:
					if picked != "healthy-disk" {
						t.Fatalf("light workload picked %q", picked)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("timed out waiting for light workload dispatch")
				}
			})
		}
	})

	t.Run("require hub", func(t *testing.T) {
		svc, hub, _, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		res := dispatchNodeResult(t, svc, "low-disk", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"require_hub":true}}`)
		if res.IsError {
			t.Fatalf("require_hub dispatch failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("require_hub picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for hub dispatch")
		}
	})

	t.Run("auto selects hub without require_hub", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		devs.samples["hub-box"] = makeSample(0.2, 64, 8, 0, proto.DiskSpace{Mount: "/", Free: 400 * testGiB, Total: 500 * testGiB})
		res := dispatchNodeResult(t, svc, "low-disk", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose"}`)
		if res.IsError {
			t.Fatalf("auto dispatch to hub failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("auto dispatch picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for hub auto dispatch")
		}
	})
}

func TestAutomaticPlacementTreatsHubAsOrdinaryCandidateAndKeepsRequireHub(t *testing.T) {
	t.Run("overloaded non-hub workers select healthy hub", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, map[string]any{"enabled": true})
		devs.mu.Lock()
		devs.samples["healthy-disk"] = makeSample(99.0, 32, 12, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
		devs.samples["low-disk"] = makeSample(99.0, 64, 16, 0, proto.DiskSpace{Mount: "/workspace", Free: 6 * testGiB, Total: 200 * testGiB})
		devs.mu.Unlock()

		res := svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "hub-box",
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: json.RawMessage(`{"tasks":[{"title":"Hub ordinary candidate","prompt":"Run on healthy hub","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"Use healthy hub","user_requested":true,"why":"Workers overloaded","placement_constraints":{"os":"linux"}}]}`),
		})
		if res.IsError {
			t.Fatalf("task_plan failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("auto placement picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for hub-box start")
		}
	})

	t.Run("require_hub true still rejects non-hub and selects hub", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, map[string]any{"enabled": true})
		// Give healthy-disk far more free RAM so only require_hub=true keeps hub-box chosen, and put hub-box over
		// its process limit briefly if needed. First check extension assign with an owner-visible pending task:
		devs.mu.Lock()
		devs.samples["healthy-disk"] = makeSample(0.1, 128, 8, 0, proto.DiskSpace{Mount: "/", Free: 500 * testGiB, Total: 1000 * testGiB})
		devs.mu.Unlock()

		// Acquire an extension lease via GET /placement/pending (owner role sees all tasks; extension role sets lease).
		pendingRec := httptest.NewRecorder()
		pendingReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/placement/pending", nil)
		pendingReq.Header.Set(assistant.RoleHeader, "extension")
		pendingReq.Header.Set(assistant.ExtensionHeader, "sched-ext")
		svc.ServeHTTP(pendingRec, pendingReq)
		if pendingRec.Code != http.StatusOK {
			t.Fatalf("pending = %d %s", pendingRec.Code, pendingRec.Body.String())
		}

		res := svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "hub-box",
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: json.RawMessage(`{"tasks":[{"title":"Require hub","prompt":"Run only on hub","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"Verify require_hub","user_requested":true,"why":"Needs hub","placement_constraints":{"require_hub":true}}]}`),
		})
		if res.IsError {
			t.Fatalf("task_plan failed: %+v", res)
		}

		listRec := httptest.NewRecorder()
		listReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/placement/pending", nil)
		svc.ServeHTTP(listRec, listReq)
		var listed struct {
			Tasks []assistantwire.PlacementPendingTask `json:"tasks"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil || len(listed.Tasks) != 1 {
			t.Fatalf("pending tasks = %d %s (err=%v)", listRec.Code, listRec.Body.String(), err)
		}
		todoID := string(listed.Tasks[0].TodoID)

		badRec := httptest.NewRecorder()
		badReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", strings.NewReader(`{"machine":"healthy-disk","reason":"try non-hub","version":1}`))
		svc.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusUnprocessableEntity || !strings.Contains(badRec.Body.String(), "hub_required") {
			t.Fatalf("non-hub assign = %d %s, want 422 hub_required", badRec.Code, badRec.Body.String())
		}

		okRec := httptest.NewRecorder()
		okReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", strings.NewReader(`{"machine":"hub-box","reason":"hub required","version":1}`))
		svc.ServeHTTP(okRec, okReq)
		if okRec.Code != http.StatusOK {
			t.Fatalf("hub assign = %d %s, want 200", okRec.Code, okRec.Body.String())
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("require_hub picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for require_hub start")
		}
	})
}

func TestAdmissionReroutePersistsMappedRepositoryCwd(t *testing.T) {
	const mapped = "/srv/repos/app"
	svc, hub, _, st := newIntegrationService(t, map[string]any{
		"enabled": true,
		"machines": map[string]any{
			"low-disk": map[string]any{"min_memory_bytes": 128 * testGiB},
		},
		"repo_paths": map[string]any{
			"github.com/example/app": map[string]any{"healthy-disk": mapped},
		},
	})
	hub.repoOrigin = "github.com/example/app"
	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "task_plan",
		Arguments: json.RawMessage(`{
			"tasks":[{
				"title":"Reroute mapped repository",
				"prompt":"Run checks",
				"cwd":"/home/dev/repo",
				"machine":"low-disk",
				"machine_policy":"flexible",
				"launcher":"",
				"readonly":true,
				"user_requested":true,
				"placement_constraints":{"candidate_machines":["healthy-disk"]}
			}]
		}`),
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
	select {
	case picked := <-hub.starts:
		if picked != "healthy-disk" {
			t.Fatalf("reroute picked %q, want healthy-disk", picked)
		}
	case <-time.After(10 * time.Second):
		st.mu.Lock()
		for _, plan := range st.plans {
			t.Logf("plan state=%s tasks=%s", plan.State, plan.Tasks)
		}
		t.Logf("statCalls=%d placements=%d", hub.statCalls, len(st.placements))
		st.mu.Unlock()
		t.Fatal("timed out waiting for rerouted start")
	}
	hub.mu.Lock()
	raw := hub.lastStart
	hub.mu.Unlock()
	var start struct {
		Cwd string `json:"cwd"`
	}
	if err := json.Unmarshal(raw, &start); err != nil {
		t.Fatal(err)
	}
	if start.Cwd != mapped {
		t.Fatalf("rerouted start cwd = %q, want mapped %q; params=%s", start.Cwd, mapped, raw)
	}
}

func TestTaskPlanTierWithExplicitExecution(t *testing.T) {
	for _, tc := range []struct {
		name, tier, fields, effort string
		preset                     models.ModelTier
		refuse                     bool
	}{
		{
			name: "codex-primary-with-claude-fallback", tier: "core",
			fields: `"runtime":"codex"`, effort: "high",
			preset: models.ModelTier{Candidates: []models.TierCandidate{
				{Launcher: "codex", Model: "example/gpt", Effort: "high"},
				{Launcher: "claude", Model: "example/sonnet", Effort: "high"},
			}},
		},
		{
			name: "explicit-codex-overrides-claude-tier", tier: "review",
			fields: `"runtime":"codex","model":"example/gpt","effort":"medium"`, effort: "medium",
			preset: models.ModelTier{Launcher: "claude", Model: "example/sonnet", Effort: "high"},
		},
		{
			name: "explicit-channel-selects-fallback", tier: "core",
			fields: `"runtime":"codex","channel":"native:codex","model":"example/gpt","effort":"medium"`, effort: "medium",
			preset: models.ModelTier{Candidates: []models.TierCandidate{
				{Launcher: "claude", Model: "example/sonnet", Effort: "high"},
				{Launcher: "codex", Model: "example/default", Effort: "high"},
			}},
		},
		{
			name: "incompatible-explicit-pair-is-refused", tier: "core",
			fields: `"runtime":"codex","channel":"native:claude","model":"example/gpt"`,
			preset: models.ModelTier{Launcher: "claude", Model: "example/sonnet"},
			refuse: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, _, st := newIntegrationService(t, nil)
			hub.mu.Lock()
			hub.launchers["healthy-disk"] = []proto.Launcher{
				{Name: "codex", Agent: "codex", Source: "path"},
				{Name: "claude", Agent: "claude", Source: "path"},
			}
			hub.mu.Unlock()
			if len(tc.preset.Candidates) > 0 {
				tc.preset.SetFirst(tc.preset.Candidates[0])
			}
			ctx := t.Context()
			profiles := models.ModelProfiles{Profiles: []models.ModelProfile{
				{ID: "test", Name: "Test", Tiers: map[string]models.ModelTier{tc.tier: tc.preset}},
			}}
			if err := st.PutSetting(ctx, models.ModelProfilesKey, profiles); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
				t.Fatal(err)
			}
			res := svc.Tool(ctx, assistant.ToolCall{
				MachineID: "hub-box", SessionID: "main-sess", Name: "task_plan",
				Arguments: json.RawMessage(`{"tasks":[{"title":"Ping","permission":"bypassPermissions","prompt":"Reply with pong","machine":"healthy-disk","cwd":"/home/dev/repo","goal":"Check task dispatch","user_requested":true,"tier":"` + tc.tier + `",` + tc.fields + `}]}`),
			})
			if tc.refuse {
				if !res.IsError || !strings.Contains(fmt.Sprint(res), "channel_unavailable: incompatible") {
					t.Fatalf("plan result = %+v, want incompatible", res)
				}
				select {
				case <-hub.starts:
					t.Fatal("incompatible plan started")
				default:
				}
				return
			}
			if res.IsError {
				t.Fatalf("task_plan failed: %+v", res)
			}
			select {
			case machine := <-hub.starts:
				if machine != "healthy-disk" {
					t.Fatalf("started on %q, want healthy-disk", machine)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for task start")
			}

			hub.mu.Lock()
			raw := hub.lastStart
			hub.mu.Unlock()
			var start struct {
				Launcher string `json:"launcher"`
				Model    string `json:"model"`
				Effort   string `json:"effort"`
				Exec     struct {
					Spec proto.ExecutionSpec `json:"spec"`
				} `json:"exec"`
			}
			if err := json.Unmarshal(raw, &start); err != nil {
				t.Fatal(err)
			}
			if start.Launcher != "codex" || start.Model != "example/gpt" || start.Effort != tc.effort ||
				start.Exec.Spec.Runtime != "codex" || start.Exec.Spec.Channel != "native:codex" {
				t.Fatalf("start = %+v, want codex / native:codex / example/gpt / %s", start, tc.effort)
			}
		})
	}
}

func TestTierViewsAndSnapshotDisplayConcreteResolvedModelNames(t *testing.T) {
	svc, _, _, st := newIntegrationService(t, map[string]any{"enabled": true})
	ctx := context.Background()

	// Configure two Persona-managed launchers with concrete default models/efforts.
	if err := st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "fast", Agent: "codex", Model: "gpt-6.2-sol", Effort: "high"}, DisplayName: "Fast"},
		{ManagedLauncher: proto.ManagedLauncher{Name: "backup", Agent: "claude", Model: "claude-sonnet-4-6", Effort: "medium"}, DisplayName: "Backup"},
	}); err != nil {
		t.Fatal(err)
	}
	// Configure an active model profile whose tier omits explicit model overrides (inheriting launcher defaults)
	// and defines a multi-candidate fallback chain.
	if err := st.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1,
		Profiles: []models.ModelProfile{{
			ID:   "prod",
			Name: "Production",
			Tiers: map[string]models.ModelTier{
				"dev": {
					Launcher:        "fast",
					CandidatePolicy: assistantwire.CandidatePolicyOrdered,
					Candidates: []assistantwire.TierCandidate{
						{Launcher: "fast"},
						{Launcher: "backup"},
					},
					Description: "Primary engineering lane",
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "prod"}); err != nil {
		t.Fatal(err)
	}

	// 1. GET /api/v1/model-profiles: tiers_resolved includes concrete resolved primary + fallback candidates.
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/model-profiles", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("model-profiles status = %d body = %s", rec.Code, rec.Body.String())
	}
	var mp struct {
		Profiles []struct {
			ID            string `json:"id"`
			TiersResolved map[string]struct {
				Model      string `json:"model"`
				Effort     string `json:"effort"`
				Candidates []struct {
					Launcher string `json:"launcher"`
					Model    string `json:"model"`
					Effort   string `json:"effort"`
				} `json:"candidates"`
			} `json:"tiers_resolved"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mp); err != nil {
		t.Fatal(err)
	}
	devResolved := mp.Profiles[0].TiersResolved["dev"]
	if devResolved.Model != "gpt-6.2-sol" || devResolved.Effort != "high" {
		t.Fatalf("tiers_resolved[dev] = %+v, want gpt-6.2-sol/high", devResolved)
	}
	if len(devResolved.Candidates) != 2 || devResolved.Candidates[1].Model != "claude-sonnet-4-6" || devResolved.Candidates[1].Effort != "medium" {
		t.Fatalf("tiers_resolved[dev].candidates = %+v, want fallback claude-sonnet-4-6/medium", devResolved.Candidates)
	}

	// 2. GET /api/v1/assistant/worker-presets?machine=healthy-disk: exposes resolved_model, resolved_effort, and fallback_models.
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/worker-presets?machine=healthy-disk", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("worker-presets status = %d body = %s", rec.Code, rec.Body.String())
	}
	var wp struct {
		Presets []struct {
			Name           string   `json:"name"`
			Model          string   `json:"model"`
			ResolvedModel  string   `json:"resolved_model"`
			ResolvedEffort string   `json:"resolved_effort"`
			FallbackModels []string `json:"fallback_models"`
		} `json:"presets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wp); err != nil {
		t.Fatal(err)
	}
	if len(wp.Presets) != 1 || wp.Presets[0].Name != "dev" || wp.Presets[0].Model != "" ||
		wp.Presets[0].ResolvedModel != "gpt-6.2-sol" || wp.Presets[0].ResolvedEffort != "high" ||
		len(wp.Presets[0].FallbackModels) != 1 || !strings.Contains(wp.Presets[0].FallbackModels[0], "claude-sonnet-4-6") {
		t.Fatalf("worker-presets = %+v", wp.Presets)
	}

	// 3. GET /api/v1/machines/healthy-disk/launchers: picker tiers carry concrete resolved_model and fallback_models.
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/machines/healthy-disk/launchers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("machine launchers status = %d body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"resolved_model":"gpt-6.2-sol"`) || !strings.Contains(rec.Body.String(), "claude-sonnet-4-6") {
		t.Fatalf("machine launchers tiers missing concrete resolved model/fallback: %s", rec.Body.String())
	}

	// 4. Assistant context snapshot (with lookup tool present) shows concrete resolved model + effort + fallback chain.
	snap := svc.Context(ctx, assistant.ContextParams{MachineID: "hub-box", SessionID: "main-sess"}).Text
	if !strings.Contains(snap, "dev (codex · gpt-6.2-sol · high / claude · claude-sonnet-4-6 · medium)") {
		t.Fatalf("assistant snapshot missing concrete tier->model mapping:\n%s", snap)
	}
}

func TestPlanAutoMachineEditAndWorkspacePreview(t *testing.T) {
	seedPlan := func(t *testing.T, st *intMemStore, id string, tasks []map[string]any) {
		t.Helper()
		raw, err := json.Marshal(tasks)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.CreateTaskPlan(context.Background(), db.TaskPlanRow{
			ID: id, Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("workspace_preview_accepts_empty_and_auto_machine_and_rejects_local_bound", func(t *testing.T) {
		svc, _, _, st := newIntegrationService(t, map[string]any{"enabled": true})
		seedPlan(t, st, "plan_empty_machine", []map[string]any{{
			"title": "Auto task", "prompt": "Run checks", "cwd": "/work/repo",
			"machine": "", "readonly": true, "role": "worker",
		}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_empty_machine/workspace-preview", strings.NewReader(`{"tasks":[{}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("empty-machine workspace preview = %d %s, want 200", rec.Code, rec.Body.String())
		}

		seedPlan(t, st, "plan_switch_auto", []map[string]any{{
			"title": "Switchable", "prompt": "Run checks", "cwd": "/work/repo",
			"machine": "low-disk", "readonly": true, "role": "worker",
			"workspace":          map[string]any{"existing": "/work/repo"},
			"workspace_inferred": true,
			"workspace_resolved": map[string]any{"machine": "low-disk", "path": "/work/repo"},
		}})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_switch_auto/workspace-preview", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("auto workspace preview = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var previewResp struct {
			Plan struct {
				Tasks []struct {
					Machine           string `json:"machine"`
					WorkspaceResolved any    `json:"workspace_resolved"`
				} `json:"tasks"`
			} `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &previewResp); err != nil {
			t.Fatal(err)
		}
		if len(previewResp.Plan.Tasks) != 1 || previewResp.Plan.Tasks[0].Machine != "" || previewResp.Plan.Tasks[0].WorkspaceResolved != nil {
			t.Fatalf("auto preview did not clear machine/workspace_resolved: %s", rec.Body.String())
		}

		seedPlan(t, st, "plan_local_existing", []map[string]any{{
			"title": "Pinned checkout", "prompt": "Edit local checkout", "cwd": "/work/repo",
			"machine": "low-disk", "readonly": false, "role": "worker",
			"workspace": map[string]any{"existing": "/work/repo"},
		}})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_local_existing/workspace-preview", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("local-bound auto preview = %d %s, want 400", rec.Code, rec.Body.String())
		}
	})

	t.Run("start_with_machine_auto_enters_auto_placement_queue_and_picks_healthy_disk", func(t *testing.T) {
		svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
		seedPlan(t, st, "plan_auto_start", []map[string]any{{
			"title": "Portable check", "prompt": "Inspect repo", "cwd": "/home/dev/repo",
			"machine": "low-disk", "machine_policy": "fixed", "readonly": true, "role": "worker",
			"workspace":          "none",
			"workspace_resolved": map[string]any{"machine": "low-disk", "path": "/home/dev/repo"},
			"reroute":            map[string]any{"from_machine": hub.devices[0].ID, "to_machine": "low-disk", "reason": "stale"},
		}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_auto_start/start", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("start with machine=auto = %d %s, want 200", rec.Code, rec.Body.String())
		}
		select {
		case startedMachine := <-hub.starts:
			if startedMachine != "healthy-disk" {
				t.Fatalf("auto placement picked %q, want healthy-disk", startedMachine)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for auto-placed start")
		}
	})

	t.Run("start_with_machine_auto_rejects_local_bound_and_omitted_machine_keeps_original", func(t *testing.T) {
		svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
		seedPlan(t, st, "plan_local_start", []map[string]any{{
			"title": "Pinned checkout", "prompt": "Inspect local checkout", "cwd": "/work/repo",
			"machine": "low-disk", "readonly": true, "role": "worker",
			"workspace": map[string]any{"existing": "/work/repo"},
		}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_local_start/start", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("local-bound auto start = %d %s, want 400", rec.Code, rec.Body.String())
		}

		// Legacy client omitting machine keeps the originally assigned machine.
		seedPlan(t, st, "plan_legacy_start", []map[string]any{{
			"title": "Legacy edit", "prompt": "Inspect repo", "cwd": "/home/dev/repo",
			"machine": "low-disk", "readonly": true, "role": "worker",
			"workspace": "none",
		}})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_legacy_start/start", strings.NewReader(`{"tasks":[{"title":"Legacy renamed"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy start = %d %s, want 200", rec.Code, rec.Body.String())
		}
		select {
		case startedMachine := <-hub.starts:
			if startedMachine != "low-disk" {
				t.Fatalf("legacy omitted machine changed target to %q, want low-disk", startedMachine)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for legacy start")
		}
	})
}
