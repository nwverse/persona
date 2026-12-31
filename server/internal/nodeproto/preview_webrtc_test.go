package nodeproto_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestPreviewWebRTCV1CapabilityIsAdditive(t *testing.T) {
	if nodeproto.PreviewWebRTCV1 != "preview_webrtc_v1" {
		t.Fatalf("PreviewWebRTCV1 = %q, want the pinned wire name preview_webrtc_v1", nodeproto.PreviewWebRTCV1)
	}
	// The node-side preview.rtc.signal handler lands in slice B2.2. Until then no node advertises the capability
	// in the default handshake, or a new hub would route signaling RPCs to a node that cannot answer them.
	if slices.Contains(nodeproto.Announced, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("Announced must not advertise %q before the B2.2 node handler exists", nodeproto.PreviewWebRTCV1)
	}
	if slices.Contains(nodeproto.Required, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("%q must stay optional, not in Required: older nodes omit it and remain on CDP", nodeproto.PreviewWebRTCV1)
	}
}
