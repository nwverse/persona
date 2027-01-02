package previeworigin_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type rtcNodeCall struct {
	method string
	params any
}

type rtcNode struct {
	calls []rtcNodeCall
	reply json.RawMessage
	err   error
}

func (n *rtcNode) call(_ context.Context, method string, params any, out any) error {
	n.calls = append(n.calls, rtcNodeCall{method: method, params: params})
	if n.err != nil {
		return n.err
	}
	if len(n.reply) > 0 && out != nil {
		if raw, ok := out.(*json.RawMessage); ok {
			*raw = append(json.RawMessage(nil), n.reply...)
		}
	}
	return nil
}

func rtcTestMux(caps []string, allowUserDevice func(*http.Request) bool, node *rtcNode) *http.ServeMux {
	if node == nil {
		node = &rtcNode{}
	}
	deps := previeworigin.Deps{
		WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				next(w, r, previeworigin.Machine{
					ConfigName: "box",
					Name:       func() string { return "Box" },
					Info: func() previeworigin.NodeInfo {
						return previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: caps}
					},
					Call: node.call,
				})
			}
		},
		Grant:           func(http.ResponseWriter, *http.Request) {},
		Full:            func(*http.Request) bool { return true },
		UserDeviceWrite: allowUserDevice,
		TrackRelayed:    func(r *http.Request) (*http.Request, func()) { return r, func() {} },
		CallErr: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadGateway)
		},
		StreamID:   func() string { return "v1" },
		MaxStreams: 8,
	}
	mux := http.NewServeMux()
	previeworigin.RegisterRoutes(mux, deps)
	return mux
}

func rtcPost(t *testing.T, mux *http.ServeMux, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/m1/preview/rtc/signal", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	return rec
}

const validRTCOffer = `{"version":1,"kind":"offer","session":"v1","tab":"tab-1","epoch":1,"generation":1,"sdp":"v=0\r\n"}`

func TestRTCSignalAuthFailsClosed(t *testing.T) {
	caps := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	for _, tc := range []struct {
		name string
		// why this predicate is false mirrors hub.userDeviceWrite: agent, extension, pairing, unscoped, read-only and
		// other-device credentials are never own signed-in full devices.
		allow func(*http.Request) bool
	}{
		{"agent or extension token", func(*http.Request) bool { return false }},
		{"unscoped pairing credential", func(*http.Request) bool { return false }},
		{"read-only device", func(*http.Request) bool { return false }},
		{"other device", func(*http.Request) bool { return false }},
		{"nil predicate", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &rtcNode{}
			mux := rtcTestMux(caps, tc.allow, node)
			rec := rtcPost(t, mux, validRTCOffer)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
			}
			if len(node.calls) != 0 {
				t.Fatalf("unauthorized caller reached the node: %+v", node.calls)
			}
			// Auth runs before body parsing: even a malformed body is refused with 403, never 400.
			rec = rtcPost(t, mux, "{")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("malformed unauthorized body: status = %d (%s), want 403", rec.Code, rec.Body.String())
			}
			if len(node.calls) != 0 {
				t.Fatalf("unauthorized malformed caller reached the node: %+v", node.calls)
			}
		})
	}

	// The owner's own signed-in full device is allowed.
	node := &rtcNode{}
	mux := rtcTestMux(caps, func(*http.Request) bool { return true }, node)
	rec := rtcPost(t, mux, validRTCOffer)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner device status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if len(node.calls) != 1 || node.calls[0].method != previeworigin.RTCMethodSignal {
		t.Fatalf("owner device node calls = %+v, want one %s", node.calls, previeworigin.RTCMethodSignal)
	}
}

func TestRTCSignalRoutesToCapableNode(t *testing.T) {
	caps := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	node := &rtcNode{}
	mux := rtcTestMux(caps, func(*http.Request) bool { return true }, node)
	for _, payload := range []string{
		validRTCOffer,
		`{"version":1,"kind":"answer","session":"v1","tab":"tab-1","epoch":1,"generation":2,"sdp":"v=0\r\n"}`,
		`{"version":1,"kind":"candidate","session":"v1","tab":"tab-1","epoch":1,"generation":3,"candidate":{"candidate":"candidate:1 1 udp 2122260223 127.0.0.1 54400 typ host","sdp_mid":"0","sdp_mline_index":0}}`,
		`{"version":1,"kind":"degrade","session":"v1","tab":"tab-1","epoch":1,"generation":4,"degrade":{"reason":"ice_timeout","detail":"no candidate pair"}}`,
		`{"version":1,"kind":"offer","session":"v1","tab":"tab-1","epoch":2,"generation":1,"sdp":"v=0\r\n","future_additive_field":{"ok":true}}`,
	} {
		rec := rtcPost(t, mux, payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("payload %s: status = %d (%s), want 200", payload, rec.Code, rec.Body.String())
		}
		var got previeworigin.RTCSignalResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("response %s: %v", rec.Body.String(), err)
		}
		if !got.OK || got.Transport != previeworigin.RTCTransportWebRTC || !got.Routed || got.Fallback != "" {
			t.Fatalf("response = %+v, want webrtc routed", got)
		}
	}
	if len(node.calls) != 5 {
		t.Fatalf("node calls = %d, want 5", len(node.calls))
	}
	first, ok := node.calls[0].params.(previeworigin.RTCSignal)
	if !ok || first.Session != "v1" || first.Tab != "tab-1" || first.Epoch != 1 || first.Generation != 1 || first.Kind != previeworigin.RTCSignalOffer {
		t.Fatalf("routed params = %#v", node.calls[0].params)
	}

	// A node reply is relayed with the hub-owned routed field preserved; the focused test below checks the
	// realistic node result shape and returned SDP/transport fields.
	replyNode := &rtcNode{reply: json.RawMessage(`{"ok":true,"transport":"webrtc","epoch":1,"generation":1}`)}
	replyMux := rtcTestMux(caps, func(*http.Request) bool { return true }, replyNode)
	rec := rtcPost(t, replyMux, validRTCOffer)
	if got := decodeRTCSignalResponse(t, rec); !got.Routed || got.Transport != previeworigin.RTCTransportWebRTC {
		t.Fatalf("relayed node reply = %+v, want routed webrtc", got)
	}

	// A node failure maps through the shared relay error mapper.
	failNode := &rtcNode{err: errors.New("node unavailable")}
	failMux := rtcTestMux(caps, func(*http.Request) bool { return true }, failNode)
	rec = rtcPost(t, failMux, validRTCOffer)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("node failure status = %d (%s), want 502", rec.Code, rec.Body.String())
	}
}

// A real node answers preview.rtc.signal with its structured result (no routed field). The hub relay must keep
// every node field and add the hub-owned routed=true decision so HTTP callers decoding RTCSignalResponse observe
// routed, transport, state, answer_sdp and trickle candidates together.
func TestRTCSignalRelayPreservesRoutedAndNodeResult(t *testing.T) {
	caps := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	nodeReply := `{"ok":true,"accepted":true,"state":"webrtc","transport":"webrtc","epoch":1,"generation":1,` +
		`"answer_sdp":"v=0\r\n","candidates":[{"candidate":"candidate:1 1 udp 2122260223 127.0.0.1 54400 typ host","sdp_mid":"0","sdp_mline_index":0}],` +
		`"future_field":{"kept":true}}`
	node := &rtcNode{reply: json.RawMessage(nodeReply)}
	mux := rtcTestMux(caps, func(*http.Request) bool { return true }, node)
	rec := rtcPost(t, mux, validRTCOffer)
	if rec.Code != http.StatusOK {
		t.Fatalf("relayed status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var got previeworigin.RTCSignalResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("response %q: %v", rec.Body.String(), err)
	}
	if !got.OK || !got.Accepted || !got.Routed || got.Transport != previeworigin.RTCTransportWebRTC ||
		got.State != nodeproto.PreviewRTCStateWebRTC || got.Fallback != "" || got.Epoch != 1 || got.Generation != 1 {
		t.Fatalf("relayed node result = %+v", got)
	}
	if got.AnswerSDP != "v=0\r\n" || len(got.Candidates) != 1 || got.Candidates[0].SDPMid != "0" || got.Candidates[0].SDPMLineIndex == nil || *got.Candidates[0].SDPMLineIndex != 0 {
		t.Fatalf("relayed SDP/candidates = %q / %+v", got.AnswerSDP, got.Candidates)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["future_field"]; !ok {
		t.Fatalf("relayed response dropped unknown node field: %s", rec.Body.String())
	}

	// routed is hub-owned: a node reply carrying routed=false cannot override it.
	node.reply = json.RawMessage(`{"ok":true,"accepted":false,"state":"idle","transport":"cdp","routed":false,"epoch":1,"generation":1}`)
	rec = rtcPost(t, mux, validRTCOffer)
	if got := decodeRTCSignalResponse(t, rec); !got.Routed {
		t.Fatalf("node response routed=false overrode hub decision: %+v", got)
	}
}

// A node answer that is valid JSON but not a JSON object (an array, number or string) cannot be relayed with the
// hub-owned routed field; the hub answers 502 instead of forwarding a malformed response.
func TestRTCSignalRejectsNonObjectNodeResult(t *testing.T) {
	caps := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	for _, reply := range []string{`[]`, `123`, `"x"`, `null`} {
		t.Run(reply, func(t *testing.T) {
			node := &rtcNode{reply: json.RawMessage(reply)}
			mux := rtcTestMux(caps, func(*http.Request) bool { return true }, node)
			rec := rtcPost(t, mux, validRTCOffer)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("node reply %s: status = %d (%s), want 502", reply, rec.Code, rec.Body.String())
			}
			if len(node.calls) != 1 || node.calls[0].method != previeworigin.RTCMethodSignal {
				t.Fatalf("node reply %s: node calls = %+v, want one %s", reply, node.calls, previeworigin.RTCMethodSignal)
			}
		})
	}
}

func TestLivePreviewWebRTCFollowsLiveModuleSwitch(t *testing.T) {
	withCaps := previeworigin.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}}
	on := []string{"modules", "module." + rtcPolicyModuleID}
	cases := []struct {
		name     string
		info     previeworigin.NodeInfo
		features []string
		want     bool
	}{
		{name: "protocol 0", info: previeworigin.NodeInfo{Protocol: 0, Capabilities: withCaps.Capabilities}, features: on},
		{name: "capability absent", info: previeworigin.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Preview}}, features: on},
		{name: "legacy manager without modules marker", info: withCaps, want: true},
		{name: "module on", info: withCaps, features: on, want: true},
		{name: "live module switch-off", info: withCaps, features: []string{"modules"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := previeworigin.LivePreviewWebRTC(tc.info, rtcModuleState(tc.features)); got != tc.want {
				t.Fatalf("LivePreviewWebRTC(%+v, features=%v) = %t, want %t", tc.info, tc.features, got, tc.want)
			}
		})
	}
}

func TestMachinePreviewWebRTCWireField(t *testing.T) {
	raw, err := json.Marshal(proto.Machine{PreviewWebRTC: true})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["preview_webrtc"]) != "true" {
		t.Fatalf("PreviewWebRTC true JSON = %s, want preview_webrtc=true", raw)
	}
	raw, err = json.Marshal(proto.Machine{})
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["preview_webrtc"]; ok {
		t.Fatalf("zero PreviewWebRTC JSON includes preview_webrtc: %s", raw)
	}
}

func TestRTCSignalOldNodeFallsBackToCDPWithoutError(t *testing.T) {
	for _, caps := range [][]string{
		{nodeproto.Preview},
		{nodeproto.Sessions, nodeproto.Preview, nodeproto.PreviewURL},
		nil,
	} {
		node := &rtcNode{}
		mux := rtcTestMux(caps, func(*http.Request) bool { return true }, node)
		for _, payload := range []string{
			validRTCOffer,
			`{"version":1,"kind":"degrade","session":"v1","tab":"tab-1","epoch":1,"generation":2,"degrade":{"reason":"capability_absent"}}`,
		} {
			rec := rtcPost(t, mux, payload)
			if rec.Code != http.StatusOK {
				t.Fatalf("caps %v: status = %d (%s), want clean 200 CDP fallback", caps, rec.Code, rec.Body.String())
			}
			var got previeworigin.RTCSignalResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("response %s: %v", rec.Body.String(), err)
			}
			if !got.OK || got.Transport != previeworigin.RTCTransportCDP || got.Routed || got.Fallback != previeworigin.RTCFallbackCapabilityAbsent {
				t.Fatalf("caps %v: response = %+v, want cdp/capability_absent not routed", caps, got)
			}
		}
		if len(node.calls) != 0 {
			t.Fatalf("old node caps %v was called: %+v", caps, node.calls)
		}
	}
}

func TestRTCSignalValidationRejectsInvalidPayloads(t *testing.T) {
	caps := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	long := strings.Repeat("x", 200)
	oversized := strings.Repeat("y", 64<<10)
	for _, tc := range []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"empty body", "", http.StatusBadRequest, "bad_request"},
		{"invalid json", "{", http.StatusBadRequest, "bad_request"},
		{"wrong version", `{"version":2,"kind":"offer","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"missing version", `{"kind":"offer","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"unknown kind", `{"version":1,"kind":"bye","session":"v1","tab":"t","epoch":1,"generation":1}`, http.StatusBadRequest, "bad_request"},
		{"missing session", `{"version":1,"kind":"offer","tab":"t","epoch":1,"generation":1,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"missing tab", `{"version":1,"kind":"offer","session":"v1","epoch":1,"generation":1,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"invalid session character", `{"version":1,"kind":"offer","session":"v 1/x","tab":"t","epoch":1,"generation":1,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"too long session", `{"version":1,"kind":"offer","session":"` + long + `","tab":"t","epoch":1,"generation":1,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"zero epoch", `{"version":1,"kind":"offer","session":"v1","tab":"t","epoch":0,"generation":1,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"zero generation", `{"version":1,"kind":"offer","session":"v1","tab":"t","epoch":1,"generation":0,"sdp":"v=0"}`, http.StatusBadRequest, "bad_request"},
		{"offer without sdp", `{"version":1,"kind":"offer","session":"v1","tab":"t","epoch":1,"generation":1}`, http.StatusBadRequest, "bad_request"},
		{"offer with candidate", `{"version":1,"kind":"offer","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"v=0","candidate":{"candidate":"c"}}`, http.StatusBadRequest, "bad_request"},
		{"answer with degrade", `{"version":1,"kind":"answer","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"v=0","degrade":{"reason":"error"}}`, http.StatusBadRequest, "bad_request"},
		{"answer without sdp", `{"version":1,"kind":"answer","session":"v1","tab":"t","epoch":1,"generation":1}`, http.StatusBadRequest, "bad_request"},
		{"candidate without candidate", `{"version":1,"kind":"candidate","session":"v1","tab":"t","epoch":1,"generation":1}`, http.StatusBadRequest, "bad_request"},
		{"candidate with sdp", `{"version":1,"kind":"candidate","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"v=0","candidate":{"candidate":"c"}}`, http.StatusBadRequest, "bad_request"},
		{"candidate control character", `{"version":1,"kind":"candidate","session":"v1","tab":"t","epoch":1,"generation":1,"candidate":{"candidate":"c\u0000"}}`, http.StatusBadRequest, "bad_request"},
		{"candidate index out of range", `{"version":1,"kind":"candidate","session":"v1","tab":"t","epoch":1,"generation":1,"candidate":{"candidate":"c","sdp_mline_index":999}}`, http.StatusBadRequest, "bad_request"},
		{"degrade missing degrade", `{"version":1,"kind":"degrade","session":"v1","tab":"t","epoch":1,"generation":1}`, http.StatusBadRequest, "bad_request"},
		{"degrade with sdp", `{"version":1,"kind":"degrade","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"v=0","degrade":{"reason":"error"}}`, http.StatusBadRequest, "bad_request"},
		{"degrade unknown reason", `{"version":1,"kind":"degrade","session":"v1","tab":"t","epoch":1,"generation":1,"degrade":{"reason":"nonsense"}}`, http.StatusBadRequest, "bad_request"},
		{"degrade detail too long", `{"version":1,"kind":"degrade","session":"v1","tab":"t","epoch":1,"generation":1,"degrade":{"reason":"error","detail":"` + strings.Repeat("d", 600) + `"}}`, http.StatusBadRequest, "bad_request"},
		{"sdp too large", `{"version":1,"kind":"offer","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"` + strings.Repeat("s", 40<<10) + `"}`, http.StatusBadRequest, "bad_request"},
		{"oversized body", `{"version":1,"kind":"offer","session":"v1","tab":"t","epoch":1,"generation":1,"sdp":"` + oversized + `"}`, http.StatusRequestEntityTooLarge, "too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &rtcNode{}
			mux := rtcTestMux(caps, func(*http.Request) bool { return true }, node)
			rec := rtcPost(t, mux, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body.String(), tc.status)
			}
			if !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("body %s lacks code %q", rec.Body.String(), tc.code)
			}
			if len(node.calls) != 0 {
				t.Fatalf("invalid payload reached the node: %+v", node.calls)
			}
		})
	}
}

func TestNegotiateRTCTransport(t *testing.T) {
	oldNode := []string{nodeproto.Preview}
	newNode := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	if got := previeworigin.NegotiateRTCTransport(true, oldNode); got.Transport != previeworigin.RTCTransportCDP || got.Fallback != previeworigin.RTCFallbackCapabilityAbsent || got.Routed {
		t.Fatalf("new hub + old node = %+v", got)
	}
	if got := previeworigin.NegotiateRTCTransport(false, newNode); got.Transport != previeworigin.RTCTransportCDP || got.Fallback != previeworigin.RTCFallbackHubLegacy || got.Routed {
		t.Fatalf("old hub + new node = %+v", got)
	}
	if got := previeworigin.NegotiateRTCTransport(true, newNode); got.Transport != previeworigin.RTCTransportWebRTC || !got.Routed || got.Fallback != "" {
		t.Fatalf("new hub + new node = %+v", got)
	}
}
