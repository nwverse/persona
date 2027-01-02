package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type modelsHub struct {
	mu            sync.Mutex
	hello         assistant.Hello
	devices       []assistant.Device
	sessions      map[string][]proto.Session
	launcherList  []proto.Launcher
	zshrc         map[string][]proto.Launcher
	hostLaunchers map[string][]proto.Launcher
}

func newModelsHub() *modelsHub {
	return &modelsHub{
		hello: assistant.Hello{
			Owner:     "owner",
			Assistant: assistant.Placement{MachineID: "server"},
		},
		sessions: map[string][]proto.Session{"server": nil},
		devices: []assistant.Device{
			{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		},
	}
}

func (h *modelsHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *modelsHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.Device == assistant.DeviceAll && p.Method == assistant.DeviceDevicesList {
		devices := h.devices
		if devices == nil {
			devices = []assistant.Device{}
			for _, id := range slices.Sorted(maps.Keys(h.sessions)) {
				devices = append(devices, assistant.Device{ID: id, Name: id, Online: true, Reachable: true})
			}
		}
		return json.Marshal(map[string]any{"devices": devices})
	}
	list, ok := h.sessions[p.Device]
	if !ok {
		return nil, fmt.Errorf("%w %q", assistant.ErrNoDevice, p.Device)
	}
	var args map[string]any
	_ = json.Unmarshal(p.Params, &args)
	switch p.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": slices.Clone(list)})
	case assistant.DeviceSessionGet:
		for _, s := range list {
			if s.SessionID == args["session_id"] {
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistant.DeviceLaunchersList:
		if args["source"] == proto.ExternalLauncherSource {
			l, has := h.zshrc[p.Device]
			if !has {
				l = h.launcherList
			}
			external := []proto.Launcher{}
			for _, item := range l {
				if proto.IsExternalLauncher(item.Name) {
					external = append(external, item)
				}
			}
			return json.Marshal(models.LauncherListing{Source: proto.ExternalLauncherSource, Launchers: external})
		}
		if host, _ := args["host"].(string); host != "" {
			if l, has := h.hostLaunchers[p.Device]; has {
				return json.Marshal(map[string]any{"launchers": l, "host": host, "host_runtime": true})
			}
		}
		if l, has := h.zshrc[p.Device]; has {
			return json.Marshal(map[string]any{"launchers": l})
		}
		if h.launcherList == nil {
			return nil, errors.New("no launcher list here")
		}
		return json.Marshal(map[string]any{"launchers": h.launcherList})
	case assistant.DeviceLaunchersProbe:
		name, _ := args["name"].(string)
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: launcherAgent(name)}})
	case assistantwire.DeviceLaunchersModelCheck:
		name, _ := args["name"].(string)
		return json.Marshal(map[string]any{"agent": launcherAgent(name)})
	}
	return json.RawMessage(`{}`), nil
}

func (h *modelsHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *modelsHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *modelsHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{OK: true}, nil
}
func (h *modelsHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *modelsHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{OK: true}, nil
}
func (h *modelsHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (h *modelsHub) Tell(string, any) error                                   { return nil }

func launcherAgent(name string) string {
	switch name {
	case "codex", "cx", "codex-cpa", "codex-gw":
		return "codex"
	case "traex":
		return "traex"
	default:
		return "claude"
	}
}

func newModelsService(t *testing.T, hub *modelsHub) (*assistant.Service, *platformtest.MemStore) {
	t.Helper()
	store := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
	})
	t.Cleanup(s.Close)
	return s, store
}

func request(s *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func putModelBinding(t *testing.T, store *platformtest.MemStore, purpose string, b assistant.ModelBinding) {
	t.Helper()
	if err := store.PutSetting(context.Background(), models.ModelRecordKey(purpose), models.ModelRecord{Revision: 1, Binding: b}); err != nil {
		t.Fatal(err)
	}
}

func putTierProfiles(t *testing.T, store *platformtest.MemStore, active string, economy, performance map[string]models.ModelTier) {
	t.Helper()
	ctx := context.Background()
	ps := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: economy},
		{ID: "performance", Name: "Performance", Tiers: performance},
	}}
	if err := store.PutSetting(ctx, models.ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: active}); err != nil {
		t.Fatal(err)
	}
}

func optInDiscovered(t *testing.T, s *assistant.Service, machine string, launchers ...proto.Launcher) {
	t.Helper()
	type update struct {
		Machine  string `json:"machine"`
		Source   string `json:"source,omitempty"`
		Launcher string `json:"launcher,omitempty"`
		Enabled  bool   `json:"enabled"`
	}
	var updates []update
	for _, l := range launchers {
		src := l.Source
		if src == "" {
			src = "zshrc"
		}
		updates = append(updates, update{
			Machine:  machine,
			Source:   src,
			Launcher: l.Name,
			Enabled:  true,
		})
	}
	body, err := json.Marshal(map[string]any{"updates": updates})
	if err != nil {
		t.Fatal(err)
	}
	w := request(s, http.MethodPut, "/api/v1/execution/discovered", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/execution/discovered: %d %s", w.Code, w.Body.String())
	}
}

// launcherFitHub: Model configuration › Agents runs "gateway", which only box has (a ~/.zshrc function there); l4 has
// Claude Code and a launcher of its own; the hub machine's list can't be read.
func launcherFitHub(t *testing.T) (*assistant.Service, *modelsHub) {
	t.Helper()
	f := newModelsHub()
	f.sessions["l4"], f.sessions["box"] = nil, nil
	f.devices = []assistant.Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "l4", Name: "l4", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"l4":  {{Name: "other", Source: "zshrc"}},
		"box": {{Name: "gateway", Source: "zshrc"}},
	}
	s, store := newModelsService(t, f)
	putModelBinding(t, store, "agent.new", assistant.ModelBinding{Provider: "launcher.gateway", Model: "gw-model", Effort: "high"})
	optInDiscovered(t, s, "l4", f.zshrc["l4"]...)
	optInDiscovered(t, s, "box", f.zshrc["box"]...)
	return s, f
}
