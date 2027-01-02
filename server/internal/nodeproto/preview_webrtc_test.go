package nodeproto_test

import (
	"encoding/json"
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
		if err := nodeproto.PreviewTabID(value).Validate(); err != nil {
			t.Fatalf("valid tab binding %q rejected: %v", value, err)
		}
		if err := nodeproto.PreviewSessionID(value).Validate(); err != nil {
			t.Fatalf("valid session binding %q rejected: %v", value, err)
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
			err := nodeproto.PreviewTabID(tc.value).Validate()
			if err == nil || err.Error() != tc.want {
				t.Fatalf("PreviewTabID(%q).Validate() = %v, want %q", tc.value, err, tc.want)
			}
			if tc.value != "" && strings.Contains(err.Error(), tc.value) {
				t.Fatalf("validation error echoed the raw binding: %v", err)
			}
		})
	}
	if err := nodeproto.PreviewSessionID("s/1").Validate(); err == nil || err.Error() != "session contains an invalid character" {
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
	for _, transport := range nodeproto.PreviewRTCTransports {
		if !transport.Valid() {
			t.Fatalf("transport %q is not valid", transport)
		}
	}
	if nodeproto.PreviewRTCTransport("bogus").Valid() {
		t.Fatal("unknown transport reported valid")
	}
	for _, reason := range nodeproto.PreviewRTCFallbackReasons {
		if !reason.Valid() {
			t.Fatalf("fallback reason %q is not valid", reason)
		}
	}
	if nodeproto.PreviewRTCFallbackReason("bogus").Valid() {
		t.Fatal("unknown fallback reason reported valid")
	}
	for _, reason := range nodeproto.PreviewRTCDegradeReasons {
		if !reason.Valid() {
			t.Fatalf("degrade reason %q is not valid", reason)
		}
	}
	if nodeproto.PreviewRTCDegradeReason("hub_legacy").Valid() {
		t.Fatal("hub-only fallback reason reported valid as a degrade reason")
	}
	if !nodeproto.PreviewRTCDegradeCapabilityAbsent.FallbackReason().Valid() {
		t.Fatal("degrade reason did not map to a valid fallback reason")
	}
}

func TestPreviewRTCWireTypesKeepJSONStrings(t *testing.T) {
	var sig nodeproto.PreviewRTCSignal
	raw := `{"version":1,"kind":"degrade","session":"session-1","tab":"tab-1","epoch":2,"generation":3,` +
		`"degrade":{"reason":"ice_timeout","detail":"no candidate pair"}}`
	if err := json.Unmarshal([]byte(raw), &sig); err != nil {
		t.Fatal(err)
	}
	if sig.Session != nodeproto.PreviewSessionID("session-1") || sig.Tab != nodeproto.PreviewTabID("tab-1") {
		t.Fatalf("decoded bindings = %q/%q", sig.Session, sig.Tab)
	}
	if sig.Degrade == nil || sig.Degrade.Reason != nodeproto.PreviewRTCDegradeICETimeout {
		t.Fatalf("decoded degrade = %+v", sig.Degrade)
	}
	result := nodeproto.PreviewRTCSignalResult{
		OK: true, Accepted: true, State: nodeproto.PreviewRTCStateWebRTC,
		Transport: nodeproto.PreviewRTCTransportWebRTC, Epoch: 2, Generation: 3,
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["transport"] != "webrtc" || fields["state"] != "webrtc" || fields["ok"] != true {
		t.Fatalf("encoded result = %s", encoded)
	}
	event := nodeproto.PreviewInputEvent{Kind: nodeproto.PreviewInputEventDegrade, Reason: nodeproto.PreviewRTCDegradeError}
	encoded, err = json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["reason"] != "error" || fields["t"] != "degrade" {
		t.Fatalf("encoded degrade event = %s", encoded)
	}
}
