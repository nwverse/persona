//go:build !persona_without_screen_share && !persona_core_only

package hubcli

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestPreviewModuleRegistrationControlsCapabilityPolicy(t *testing.T) {
	base := previeworigin.NodeInfo{
		Protocol:     1,
		Version:      "test",
		Capabilities: []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1},
	}
	state := func(features []string) taskcaps.ModuleState {
		return taskcaps.NewModuleState(true, nil, features, taskcaps.ModulesAnnounced(features))
	}
	off := previeworigin.LiveNodeInfo(base, state([]string{"modules"}))
	if slices.Contains(off.Capabilities, nodeproto.PreviewWebRTCV1) || !slices.Contains(off.Capabilities, nodeproto.Preview) {
		t.Fatalf("disabled module capabilities = %v, want preview without preview_webrtc_v1", off.Capabilities)
	}
	on := previeworigin.LiveNodeInfo(base, state([]string{"modules", "module." + previewScreenShareModule}))
	if !slices.Contains(on.Capabilities, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("enabled module capabilities = %v, want preview_webrtc_v1", on.Capabilities)
	}
	legacy := previeworigin.LiveNodeInfo(base, state(nil))
	if !slices.Contains(legacy.Capabilities, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("legacy manager capabilities = %v, want preview_webrtc_v1", legacy.Capabilities)
	}
}
