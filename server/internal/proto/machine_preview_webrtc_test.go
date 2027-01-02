package proto

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type machinePreviewWebRTCFixture struct {
	Version int `json:"version"`
	Cases   []struct {
		Name             string          `json:"name"`
		Projection       string          `json:"projection"`
		NodeProtocol     int             `json:"node_protocol"`
		NodeCapabilities []string        `json:"node_capabilities"`
		ModuleFeatures   []string        `json:"module_features"`
		PreviewWebRTC    bool            `json:"preview_webrtc"`
		JSON             json.RawMessage `json:"wire"`
	} `json:"cases"`
}

func TestMachinePreviewWebRTCWireFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "preview-rtc", "machine-projection.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture machinePreviewWebRTCFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("machine projection fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	profiles := map[string]bool{}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			profiles[tc.Projection] = true
			var wireFields map[string]json.RawMessage
			if err := json.Unmarshal(tc.JSON, &wireFields); err != nil {
				t.Fatalf("fixture wire JSON = %s: %v", tc.JSON, err)
			}
			var decoded Machine
			if err := json.Unmarshal(tc.JSON, &decoded); err != nil {
				t.Fatalf("decode wire %s: %v", tc.JSON, err)
			}
			if decoded.PreviewWebRTC != tc.PreviewWebRTC {
				t.Fatalf("decoded preview_webrtc = %t, want %t", decoded.PreviewWebRTC, tc.PreviewWebRTC)
			}
			wantWire, wantPresent := wireFields["preview_webrtc"]

			marshaled, err := json.Marshal(Machine{PreviewWebRTC: tc.PreviewWebRTC})
			if err != nil {
				t.Fatal(err)
			}
			var gotFields map[string]json.RawMessage
			if err := json.Unmarshal(marshaled, &gotFields); err != nil {
				t.Fatal(err)
			}
			gotWire, gotPresent := gotFields["preview_webrtc"]
			if gotPresent != wantPresent {
				t.Fatalf("marshaled preview_webrtc presence = %t, want %t (wire %s)", gotPresent, wantPresent, tc.JSON)
			}
			if wantPresent && string(gotWire) != string(wantWire) {
				t.Fatalf("marshaled preview_webrtc = %s, want %s", gotWire, wantWire)
			}
			var roundTrip Machine
			if err := json.Unmarshal(marshaled, &roundTrip); err != nil {
				t.Fatal(err)
			}
			if roundTrip.PreviewWebRTC != tc.PreviewWebRTC {
				t.Fatalf("round-trip preview_webrtc = %t, want %t", roundTrip.PreviewWebRTC, tc.PreviewWebRTC)
			}
		})
	}
	for _, profile := range []string{"legacy", "module-off", "module-on"} {
		if !profiles[profile] {
			t.Fatalf("machine projection fixture lacks the %s profile", profile)
		}
	}
}
