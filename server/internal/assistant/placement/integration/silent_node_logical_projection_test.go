package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type connectedAtTestDevices struct {
	*intTestDevices
	connectedAt map[string]time.Time
}

func (d *connectedAtTestDevices) ConnectedAt(id string) time.Time {
	return d.connectedAt[id]
}

type logicalStoreWrapper struct {
	*intMemStore
	ports.LogicalConversationStore
	convs []db.LogicalConversation
}

func newSilentTestStore(t *testing.T, adm map[string]any) *intMemStore {
	t.Helper()
	st := &intMemStore{
		MemStore:       &platformtest.MemStore{},
		planUpdated:    make(chan db.TaskPlanRow, 16),
		placementAdded: make(chan struct{}, 1),
	}
	if err := st.PutSetting(context.Background(), "assistant", map[string]any{
		"machine_id": "hub-box",
		"main":       "main-sess",
	}); err != nil {
		t.Fatal(err)
	}
	if adm != nil {
		if err := st.PutSetting(context.Background(), "assistant.admission", adm); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func (s *logicalStoreWrapper) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return s.convs, nil
}

func (s *logicalStoreWrapper) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	for i := range s.convs {
		if s.convs[i].MachineID == machine && s.convs[i].SessionID == session {
			cp := s.convs[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func TestMachinesListNeverSampledSilentNodeIsUnresponsive(t *testing.T) {
	hub := newIntTestHub()
	hub.devices = []assistant.Device{
		{ID: "hub-box", Name: "Hub", Kind: "local", Home: "/home/dev", Online: true, Reachable: true},
		{ID: "silent-never", Name: "SilentNever", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true},
		{ID: "just-joined", Name: "JustJoined", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true},
	}
	baseDevs := newIntTestDevices(hub)
	baseDevs.machines["silent-never"] = &proto.Machine{ID: "silent-never", Name: "SilentNever", Kind: "remote", OS: "linux", Online: true}
	baseDevs.machines["just-joined"] = &proto.Machine{ID: "just-joined", Name: "JustJoined", Kind: "remote", OS: "linux", Online: true}
	baseDevs.extraIDs = append(baseDevs.extraIDs, "silent-never", "just-joined")
	devs := &connectedAtTestDevices{
		intTestDevices: baseDevs,
		connectedAt: map[string]time.Time{
			"hub-box":      time.Now().Add(-10 * time.Minute),
			"silent-never": time.Now().Add(-5 * time.Minute),
			"just-joined":  time.Now().Add(-30 * time.Second),
		},
	}
	st := newSilentTestStore(t, map[string]any{"enabled": true})
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})

	res := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "machines_list",
		Arguments: json.RawMessage(`{}`),
	})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("machines_list failed: %+v", res)
	}
	var out struct {
		Machines []struct {
			ID          string `json:"id"`
			State       string `json:"state"`
			StateReason struct {
				Value map[string]any `json:"value"`
			} `json:"state_reason"`
		} `json:"machines"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("decode machines_list: %v (%s)", err, res.Content[0].Text)
	}
	byID := map[string]struct {
		state  string
		reason map[string]any
	}{}
	for _, m := range out.Machines {
		byID[m.ID] = struct {
			state  string
			reason map[string]any
		}{m.State, m.StateReason.Value}
	}
	silent := byID["silent-never"]
	if silent.state != "unresponsive" || silent.reason["category"] != "no_recent_report" || silent.reason["last_report_age_seconds"].(float64) < 290 {
		t.Fatalf("never-sampled silent node reported as %+v (%s)", silent, res.Content[0].Text)
	}
	if joined := byID["just-joined"]; joined.state != "online" {
		t.Fatalf("newly connected node without first sample must stay online, got %+v (%s)", joined, res.Content[0].Text)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil)
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("machine-resources status = %d body = %s", rec.Code, rec.Body.String())
	}
	var httpResp assistantwire.MachineResourcesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &httpResp); err != nil {
		t.Fatal(err)
	}
	for _, m := range httpResp.Machines {
		if string(m.ID) == "silent-never" && (m.State != assistantwire.MachineResourceStateUnresponsive || m.Online) {
			t.Fatalf("machine-resources silent-never = %+v, want unresponsive/offline", m)
		}
	}
}

func TestMachinesListOfflinePhysicalRootWithActiveLogicalSegmentStaysOffline(t *testing.T) {
	hub := newIntTestHub()
	// Simulate Hub devices.list reporting offline-box as online/reachable due to logical transport projection.
	hub.devices = []assistant.Device{
		{ID: "hub-box", Name: "Hub", Kind: "local", Home: "/home/dev", Online: true, Reachable: true},
		{ID: "offline-box", Name: "Offline", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true},
		{ID: "healthy-disk", Name: "Healthy Disk", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true},
	}
	hub.sessions["healthy-disk"] = []proto.Session{
		{SessionID: "seg-2", Cwd: "/home/dev/.persona/assistant", Assistant: true, Status: proto.StatusIdle},
	}
	baseDevs := newIntTestDevices(hub)
	devs := &connectedAtTestDevices{
		intTestDevices: baseDevs,
		connectedAt: map[string]time.Time{
			"hub-box":      time.Now().Add(-10 * time.Minute),
			"healthy-disk": time.Now().Add(-10 * time.Minute),
		},
	}
	st := &logicalStoreWrapper{
		intMemStore: newSilentTestStore(t, map[string]any{"enabled": true}),
		convs: []db.LogicalConversation{{
			MachineID: "offline-box",
			SessionID: "chat-1",
			Epoch:     2,
			Segments: []logwire.Segment{
				{ID: "seg-1", MachineID: "offline-box", SessionID: "chat-1", State: "retired"},
				{ID: "seg-2", MachineID: "healthy-disk", SessionID: "seg-2", State: "active"},
			},
		}},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil)
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("machine-resources status = %d body = %s", rec.Code, rec.Body.String())
	}
	var httpResp assistantwire.MachineResourcesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &httpResp); err != nil {
		t.Fatal(err)
	}
	foundOffline := false
	for _, m := range httpResp.Machines {
		if string(m.ID) == "offline-box" {
			foundOffline = true
			if m.State != assistantwire.MachineResourceStateOffline || m.Online {
				t.Fatalf("offline physical root leaked online state: %+v", m)
			}
		}
		if string(m.ID) == "healthy-disk" && (m.State != assistantwire.MachineResourceStateOnline || !m.Online) {
			t.Fatalf("healthy-disk = %+v, want online", m)
		}
	}
	if !foundOffline {
		t.Fatalf("offline-box missing from machine-resources: %+v", httpResp.Machines)
	}
	for _, r := range httpResp.Recommendations {
		if r.MachineID == "offline-box" && (r.Eligible || len(r.Exclusions) != 1 || r.Exclusions[0].Key != "offline") {
			t.Fatalf("offline-box recommendation = %+v, want excluded as offline", r)
		}
	}
}

func TestMachinesListExcludesRemovedPhysicalPureLogicalAlias(t *testing.T) {
	hub := newIntTestHub()
	// Hub devices.list includes a derived alias for a removed physical root whose logical chat runs on healthy-disk.
	hub.devices = []assistant.Device{
		{ID: "hub-box", Name: "Hub", Kind: "local", Home: "/home/dev", Online: true, Reachable: true},
		{ID: "removed-root", Name: "Removed Root", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true},
		{ID: "healthy-disk", Name: "Healthy Disk", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true},
	}
	hub.sessions["healthy-disk"] = []proto.Session{
		{SessionID: "seg-2", Cwd: "/home/dev/.persona/assistant", Assistant: true, Status: proto.StatusIdle},
	}
	baseDevs := newIntTestDevices(hub)
	devs := &connectedAtTestDevices{
		intTestDevices: baseDevs,
		connectedAt: map[string]time.Time{
			"hub-box":      time.Now().Add(-10 * time.Minute),
			"healthy-disk": time.Now().Add(-10 * time.Minute),
		},
	}
	st := &logicalStoreWrapper{
		intMemStore: newSilentTestStore(t, map[string]any{"enabled": true}),
		convs: []db.LogicalConversation{{
			MachineID: "removed-root",
			SessionID: "chat-removed",
			Epoch:     2,
			Segments: []logwire.Segment{
				{ID: "seg-1", MachineID: "removed-root", SessionID: "chat-removed", State: "retired"},
				{ID: "seg-2", MachineID: "healthy-disk", SessionID: "seg-2", State: "active"},
			},
		}},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil)
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("machine-resources status = %d body = %s", rec.Code, rec.Body.String())
	}
	var httpResp assistantwire.MachineResourcesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &httpResp); err != nil {
		t.Fatal(err)
	}
	for _, m := range httpResp.Machines {
		if string(m.ID) == "removed-root" {
			t.Fatalf("removed physical pure logical alias must be excluded from machine-resources, got %+v", m)
		}
	}
	for _, r := range httpResp.Recommendations {
		if r.MachineID == "removed-root" {
			t.Fatalf("removed physical pure logical alias must be excluded from recommendations, got %+v", r)
		}
	}

	agentsRes := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "agents_list",
		Arguments: json.RawMessage(`{"state":"all"}`),
	})
	if agentsRes.IsError || len(agentsRes.Content) == 0 {
		t.Fatalf("agents_list failed: %+v", agentsRes)
	}
	if text := agentsRes.Content[0].Text; strings.Contains(text, "Removed Root") || strings.Contains(strings.ToLower(text), "offline") {
		t.Fatalf("agents_list leaked pure logical alias into offline hint: %s", text)
	}
}
