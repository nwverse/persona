package nodeproto_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestPreviewWebRTCV1CapabilityIsAdditive(t *testing.T) {
	if nodeproto.PreviewWebRTCV1 != "preview_webrtc_v1" {
		t.Fatalf("PreviewWebRTCV1 = %q, want the pinned wire name preview_webrtc_v1", nodeproto.PreviewWebRTCV1)
	}
	// The capability is advertised dynamically in node.info only while the screen-share module is active and its
	// media service implements the node's preview.rtc.signal port, so it never joins the static Announced list.
	if slices.Contains(nodeproto.Announced, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("Announced must not statically advertise %q", nodeproto.PreviewWebRTCV1)
	}
	if slices.Contains(nodeproto.Required, nodeproto.PreviewWebRTCV1) {
		t.Fatalf("%q must stay optional, not in Required: older nodes omit it and remain on CDP", nodeproto.PreviewWebRTCV1)
	}
}

func TestPreviewRTCBindingValidation(t *testing.T) {
	if nodeproto.PreviewRTCBindingMaxBytes != 128 {
		t.Fatalf("PreviewRTCBindingMaxBytes = %d, want 128", nodeproto.PreviewRTCBindingMaxBytes)
	}
	for _, value := range []string{"tab-1", "session_1.id:2", "AZaz09", strings.Repeat("a", nodeproto.PreviewRTCBindingMaxBytes)} {
		if err := nodeproto.ValidatePreviewRTCBinding("tab", value); err != nil {
			t.Fatalf("valid binding %q rejected: %v", value, err)
		}
	}
	for _, tc := range []struct {
		name  string
		value string
		want  string
	}{
		{"empty", "", "tab is required"},
		{"slash", "tab/1", "tab contains an invalid character"},
		{"space", "tab 1", "tab contains an invalid character"},
		{"control_tab", "tab\t1", "tab contains an invalid character"},
		{"control_newline", "tab\n1", "tab contains an invalid character"},
		{"control_nul", "tab\x001", "tab contains an invalid character"},
		{"question", "tab?1", "tab contains an invalid character"},
		{"overlong", strings.Repeat("a", nodeproto.PreviewRTCBindingMaxBytes+1), "tab is too long"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := nodeproto.ValidatePreviewRTCBinding("tab", tc.value)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("ValidatePreviewRTCBinding(%q) = %v, want %q", tc.value, err, tc.want)
			}
			if tc.value != "" && strings.Contains(err.Error(), tc.value) {
				t.Fatalf("validation error echoed the raw binding: %v", err)
			}
		})
	}
	if err := nodeproto.ValidatePreviewRTCBinding("session", "s/1"); err == nil || err.Error() != "session contains an invalid character" {
		t.Fatalf("session validation = %v", err)
	}
}

func TestPreviewRTCWireEnumsAreClosedSets(t *testing.T) {
	for _, kind := range nodeproto.PreviewRTCSignalKinds {
		if !kind.Valid() {
			t.Fatalf("signal kind %q is not valid", kind)
		}
	}
	if nodeproto.PreviewRTCSignalKind("bogus").Valid() {
		t.Fatal("unknown signal kind reported valid")
	}
	for _, state := range nodeproto.PreviewRTCStates {
		if !state.Valid() {
			t.Fatalf("state %q is not valid", state)
		}
	}
	if nodeproto.PreviewRTCState("bogus").Valid() {
		t.Fatal("unknown state reported valid")
	}
	for _, kind := range nodeproto.PreviewInputEventKinds {
		if !kind.Valid() {
			t.Fatalf("input event kind %q is not valid", kind)
		}
	}
	if nodeproto.PreviewInputEventKind("bogus").Valid() {
		t.Fatal("unknown input event kind reported valid")
	}
	for _, typ := range nodeproto.PreviewInputEventTypes {
		if !typ.Valid() {
			t.Fatalf("input event type %q is not valid", typ)
		}
	}
	if nodeproto.PreviewInputEventType("bogus").Valid() {
		t.Fatal("unknown input event type reported valid")
	}
}
