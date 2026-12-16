package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorAssistantSettingAndNodeConfigure(t *testing.T) {
	h := &cursorPermModeHost{
		launcherDefaultsHost: &launcherDefaultsHost{launcherInventoryHost: newLauncherInventoryHost()},
	}
	h.device.ExternalInventory = false
	if err := h.Store().PutSetting(t.Context(), discoveredOptInKey, defaultDiscoveredOptInStore()); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	c.models.Zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "cursor", Agent: "cursor", Source: "zshrc", DisplayName: "Cursor"},
		},
	}
	c.LauncherRoutes()
	c.MachineLauncherRoutes()

	// Default is false (opt-in / fail-closed).
	if c.CursorAssistantEnabled(t.Context()) {
		t.Fatal("default CursorAssistantEnabled = true, want false")
	}

	readCursorAssistantCall := func() (found bool, on bool) {
		for _, call := range c.NodeConnectCalls(t.Context(), "server") {
			if call.Method != "node.configure" {
				continue
			}
			var payload map[string]any
			if json.Unmarshal(call.Params, &payload) == nil {
				if v, ok := payload[cursorAssistantField].(bool); ok {
					return true, v
				}
			}
		}
		return false, false
	}

	if found, on := readCursorAssistantCall(); !found || on {
		t.Fatalf("NodeConnectCalls cursor_assistant = (found=%v, on=%v), want (true, false)", found, on)
	}

	// PUT /api/v1/launchers/cursor {"assistant_enabled": true} persists and returns true.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/launchers/cursor", strings.NewReader(`{"assistant_enabled":true}`))
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/launchers/cursor = %d %s, want 200", w.Code, w.Body.String())
	}
	var putResp struct {
		Launcher LauncherView `json:"launcher"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &putResp); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if putResp.Launcher.AssistantEnabled == nil || !*putResp.Launcher.AssistantEnabled {
		t.Fatalf("PUT response assistant_enabled = %v, want true", putResp.Launcher.AssistantEnabled)
	}
	if !c.CursorAssistantEnabled(t.Context()) {
		t.Fatal("CursorAssistantEnabled after PUT true = false, want true")
	}
	if found, on := readCursorAssistantCall(); !found || !on {
		t.Fatalf("NodeConnectCalls after PUT true = (found=%v, on=%v), want (true, true)", found, on)
	}

	// Toggling back off persists false.
	offReq := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/launchers/cursor", strings.NewReader(`{"assistant_enabled":false}`))
	offW := httptest.NewRecorder()
	h.mux.ServeHTTP(offW, offReq)
	if offW.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/launchers/cursor false = %d %s, want 200", offW.Code, offW.Body.String())
	}
	if c.CursorAssistantEnabled(t.Context()) {
		t.Fatal("CursorAssistantEnabled after PUT false = true, want false")
	}
}

func TestCursorAssistantCapabilityGatedCompatibility(t *testing.T) {
	h := &cursorPermModeHost{
		launcherDefaultsHost: &launcherDefaultsHost{launcherInventoryHost: newLauncherInventoryHost()},
	}
	c := New(h)

	// Cursor is never unconditionally headless.
	if dispatchcap.HeadlessAgent("cursor") {
		t.Fatal("dispatchcap.HeadlessAgent(\"cursor\") = true, want false (must be capability-gated)")
	}

	capableProvider := ModelProvider{
		ID:                "launcher.cursor",
		Kind:              "launcher",
		Source:            "zshrc",
		Agent:             "cursor",
		Machines:          []string{"box-a", "box-b"},
		assistantMachines: []string{"box-a"},
	}
	unadvertisedProvider := ModelProvider{
		ID:       "launcher.cursor",
		Kind:     "launcher",
		Source:   "zshrc",
		Agent:    "cursor",
		Machines: []string{"box-b"},
	}

	cases := []struct {
		name     string
		purpose  ModelPurpose
		provider ModelProvider
		want     bool
	}{
		{"assistant on advertising node", ModelPurpose{ID: "assistant", Kind: "launcher", CategoryID: "assistant", MachineID: "box-a"}, capableProvider, true},
		{"assistant.main on advertising node", ModelPurpose{ID: dispatchcap.PurposeMain, Kind: "launcher", Parent: "assistant", CategoryID: "assistant", MachineID: "box-a"}, capableProvider, true},
		{"assistant with empty machine when any node advertises", ModelPurpose{ID: "assistant", Kind: "launcher", CategoryID: "assistant"}, capableProvider, true},
		{"assistant on non-advertising node", ModelPurpose{ID: "assistant", Kind: "launcher", CategoryID: "assistant", MachineID: "box-b"}, capableProvider, false},
		{"assistant.main on non-advertising node", ModelPurpose{ID: dispatchcap.PurposeMain, Kind: "launcher", Parent: "assistant", CategoryID: "assistant", MachineID: "box-b"}, capableProvider, false},
		{"assistant when no node advertises", ModelPurpose{ID: "assistant", Kind: "launcher", CategoryID: "assistant"}, unadvertisedProvider, false},
		{"inbox.agent rejected even on advertising node", ModelPurpose{ID: PurposeAgent, Kind: "launcher", Parent: "assistant", CategoryID: "assistant", MachineID: "box-a"}, capableProvider, false},
		{"lark.agent rejected even on advertising node", ModelPurpose{ID: PurposeLarkAgent, Kind: "launcher", Parent: "assistant", CategoryID: "assistant", MachineID: "box-a"}, capableProvider, false},
		{"meeting.room rejected even on advertising node", ModelPurpose{ID: kb.PurposeMeetingRoom, Kind: "launcher", Parent: "assistant", CategoryID: "assistant", MachineID: "box-a"}, capableProvider, false},
		{"assistant.supervise rejected even on advertising node", ModelPurpose{ID: dispatchcap.PurposeSupervise, Kind: "launcher", Parent: "assistant", CategoryID: "assistant", MachineID: "box-a"}, capableProvider, false},
		{"schedule rejected even on advertising node", ModelPurpose{ID: "schedule", Kind: "launcher", Parent: "assistant", CategoryID: "assistant", MachineID: "box-a"}, capableProvider, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.ModelProviderCompatible(tc.purpose, tc.provider, nil); got != tc.want {
				t.Fatalf("ModelProviderCompatible(%s, machine=%q) = %v, want %v", tc.purpose.ID, tc.purpose.MachineID, got, tc.want)
			}
		})
	}

	// ModelLauncherCompatible and AssistantLaunchersOf mirror the exact node capability flag.
	capableLauncher := assistantwire.ConfiguredLauncher{
		Launcher:  proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc", Assistant: true},
		AgentType: "cursor",
	}
	plainLauncher := assistantwire.ConfiguredLauncher{
		Launcher:  proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc", Assistant: false},
		AgentType: "cursor",
	}
	asstPurpose := ModelPurpose{ID: "assistant", Kind: "launcher", Launch: "headless", MachineID: "box-a"}
	if !c.ModelLauncherCompatible(asstPurpose, capableLauncher, nil) {
		t.Fatal("ModelLauncherCompatible(assistant, cursor Assistant=true) = false, want true")
	}
	if c.ModelLauncherCompatible(asstPurpose, plainLauncher, nil) {
		t.Fatal("ModelLauncherCompatible(assistant, cursor Assistant=false) = true, want false")
	}
	if c.ModelLauncherCompatible(ModelPurpose{ID: PurposeAgent, Kind: "launcher", Launch: "headless", MachineID: "box-a"}, capableLauncher, nil) {
		t.Fatal("ModelLauncherCompatible(inbox.agent, cursor Assistant=true) = true, want false")
	}

	ctx := context.Background()
	allowedCapable, err := c.AssistantLaunchersOf(ctx, "box-a", []assistantwire.ConfiguredLauncher{capableLauncher})
	if err != nil {
		t.Fatalf("AssistantLaunchersOf(capable): %v", err)
	}
	if !slices.ContainsFunc(allowedCapable, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == "cursor" }) {
		t.Fatalf("AssistantLaunchersOf(capable) = %+v, want cursor included", allowedCapable)
	}

	allowedPlain, err := c.AssistantLaunchersOf(ctx, "box-b", []assistantwire.ConfiguredLauncher{plainLauncher})
	if err != nil {
		t.Fatalf("AssistantLaunchersOf(plain): %v", err)
	}
	if slices.ContainsFunc(allowedPlain, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == "cursor" }) {
		t.Fatalf("AssistantLaunchersOf(plain) = %+v, want cursor excluded", allowedPlain)
	}
}
