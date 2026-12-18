package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
)

type localSummaryDevices struct {
	*devices.Devices
	mu        sync.Mutex
	summaries map[string]devices.Summary
}

func (d *localSummaryDevices) Canonical(id string) string { return id }

func (d *localSummaryDevices) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.summaries[id]
	return ok
}

func (d *localSummaryDevices) Summary(id string) (devices.Summary, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.summaries[id]
	return s, ok
}

func (d *localSummaryDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]devices.Summary, 0, len(d.summaries))
	for _, s := range d.summaries {
		out = append(out, s)
	}
	return out
}

type trackRegistryStore struct {
	*platformtest.MemStore
	tracks []db.Track
}

func (s *trackRegistryStore) Tracks(context.Context) ([]db.Track, error) { return s.tracks, nil }

type extTrackKindsStub struct {
	assistant.ExtensionTools
	mu    sync.Mutex
	calls int
	err   error
	raw   json.RawMessage
}

func (e *extTrackKindsStub) DomainTrackKindsJSON(context.Context) (json.RawMessage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if e.err != nil {
		return nil, e.err
	}
	return e.raw, nil
}

type offlineDeviceHub struct {
	fleetTurnHub
	deviceErr atomic.Pointer[error]
}

func (h *offlineDeviceHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceDevicesList {
		h.reads.Add(1)
		if ep := h.deviceErr.Load(); ep != nil && *ep != nil {
			return nil, *ep
		}
	}
	return h.fleetTurnHub.DeviceCall(ctx, call)
}

func TestTrackRegistryDoesNotCacheFailedExtensionKindsFor30s(t *testing.T) {
	st := &trackRegistryStore{
		MemStore: &platformtest.MemStore{},
		tracks: []db.Track{
			{Slug: "space-a", Kind: "ext-kind-a", Title: "Space A", Template: "space", DirName: "tracks/space-a"},
		},
	}
	ext := &extTrackKindsStub{err: errors.New("extensions still starting")}
	s := assistant.New(assistant.Options{
		Hub:     &fleetTurnHub{},
		Devices: devices.New(devices.Options{}),
		Store:   func() assistant.Store { return st },
		Logf:    t.Logf,
	})
	s.SetExtensions(ext)

	getTracks := func() []assistantwire.Track {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/tracks", nil)
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/assistant/tracks status = %d body = %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Tracks []assistantwire.Track `json:"tracks"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode /api/v1/assistant/tracks: %v", err)
		}
		return out.Tracks
	}

	hasSpaceA := func(list []assistantwire.Track) bool {
		for _, tr := range list {
			if tr.Slug == "space-a" {
				return true
			}
		}
		return false
	}

	// First read while extensions are not ready yet: space-a is not yet visible, and the incomplete list must not be cached for 30s.
	if hasSpaceA(getTracks()) {
		t.Fatal("space-a should not be visible while extension track kinds returned an error")
	}

	// Once extensions finish starting, the very next read immediately sees space-a without waiting 30s.
	ext.mu.Lock()
	ext.err = nil
	ext.raw = json.RawMessage(`[{"id":"ext-kind-a","title":"Ext Kind A","extension":"ext-a","config":{"schema":1,"template":"space","context":"track","supervision":"none","assembly":"track","attention":{"push_cap":"P1","deep_default":"quick","enter_mode":"none"}}}]`)
	ext.mu.Unlock()

	if !hasSpaceA(getTracks()) {
		t.Fatal("space-a missing after extension kinds recovered; failed read was cached")
	}
	ext.mu.Lock()
	calls := ext.calls
	ext.mu.Unlock()
	if calls < 2 {
		t.Fatalf("DomainTrackKindsJSON calls = %d, want >= 2", calls)
	}
}

func TestInProcessDevicesSurviveOfflineHubBus(t *testing.T) {
	st := &platformtest.MemStore{}
	if err := st.PutSetting(t.Context(), "assistant.settings", map[string]any{
		"machine_id":        "box-1",
		"machine_fallbacks": []string{"box-2"},
	}); err != nil {
		t.Fatal(err)
	}
	hub := &offlineDeviceHub{}
	offline := bus.ErrOffline
	hub.deviceErr.Store(&offline)
	local := &localSummaryDevices{
		Devices: devices.New(devices.Options{}),
		summaries: map[string]devices.Summary{
			"box-1": {ID: "box-1", Name: "Box One", Online: true, Reachable: true},
		},
	}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: local,
		Store:   func() assistant.Store { return st },
	})

	// FeishuView runs through the service without failing even while the hub device RPC is offline.
	_ = s.FeishuView(t.Context())
	if got := hub.reads.Load(); got != 0 {
		t.Fatalf("hub devices.list RPC reads = %d, want 0 when local summary handles lookups", got)
	}
}
