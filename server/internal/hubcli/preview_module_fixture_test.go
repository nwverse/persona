package hubcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
)

func TestPreviewMachineProjectionFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "preview-rtc", "machine-projection.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int `json:"version"`
		Cases   []struct {
			Name             string   `json:"name"`
			Projection       string   `json:"projection"`
			NodeProtocol     int      `json:"node_protocol"`
			NodeCapabilities []string `json:"node_capabilities"`
			ModuleFeatures   []string `json:"module_features"`
			PreviewWebRTC    bool     `json:"preview_webrtc"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("machine projection fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			caps := slices.Clone(tc.NodeCapabilities)
			info := previeworigin.NodeInfo{Protocol: tc.NodeProtocol, Capabilities: caps}
			features := slices.Clone(tc.ModuleFeatures)
			state := taskcaps.NewModuleState(true, nil, features, taskcaps.ModulesAnnounced(features))
			got := previeworigin.LivePreviewWebRTC(info, state)
			if got != tc.PreviewWebRTC {
				t.Fatalf("%s projection preview_webrtc = %t, want %t", tc.Projection, got, tc.PreviewWebRTC)
			}
			if !slices.Equal(caps, tc.NodeCapabilities) || !slices.Equal(features, tc.ModuleFeatures) {
				t.Fatalf("projection mutated fixture inputs: caps=%v features=%v", caps, features)
			}
		})
	}
}
