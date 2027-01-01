package previeworigin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// WebRTC signaling for the remote browser preview (RFC #51948 Track B, slice B2.1).
//
// The signaling envelope is versioned and strictly additive: an old peer ignores unknown fields and never sees the
// preview.rtc.signal node method, a node without nodeproto.PreviewWebRTCV1 is never called and answers a clean CDP
// fallback, and an old hub has no signaling route at all so a new node stays on the Phase 1 CDP stream. No media
// passes through the hub; the hub only validates signaling and routes it to a capable node bound to the preview
// session and tab. Slice B2.1 delivers this stateless relay plus the property-tested reference fallback model in
// rtc_fsm.go; the Hub runtime does not instantiate the state machine yet, so the 4 s timeout and stale-signal
// rejection are not enforced at runtime until a later slice wires it into the negotiation owner.
const (
	// RTCSignalVersion is the signaling envelope version this code reads and writes. A different version fails
	// closed instead of guessing the shape.
	RTCSignalVersion = 1
	// RTCMethodSignal is the node RPC that accepts one validated signaling envelope on a capable node.
	RTCMethodSignal = "preview.rtc.signal"

	// previewScreenShareModule is the built-in module providing the node preview.rtc.signal media service.
	previewScreenShareModule = "screen-share"
	// PreviewScreenShareModuleFeature is the hub feature flag the root registers with its live node module sync so a
	// runtime screen-share switch pushes node.configure to connected nodes.
	PreviewScreenShareModuleFeature = "module." + previewScreenShareModule

	// Signaling payload kinds.
	RTCSignalOffer     = "offer"
	RTCSignalAnswer    = "answer"
	RTCSignalCandidate = "candidate"
	RTCSignalDegrade   = "degrade"

	// Preview transports chosen by NegotiateRTCTransport.
	RTCTransportWebRTC = "webrtc"
	RTCTransportCDP    = "cdp"

	// Fallback reasons: capability_absent and unsupported fall back immediately, ice_timeout comes from the bounded
	// connecting timeout, error is an explicit transport/degrade failure, and hub_legacy describes an old hub that
	// has no signaling route and keeps CDP without ever signaling the node.
	RTCFallbackCapabilityAbsent = "capability_absent"
	RTCFallbackICETimeout       = "ice_timeout"
	RTCFallbackError            = "error"
	RTCFallbackUnsupported      = "unsupported"
	RTCFallbackHubLegacy        = "hub_legacy"
)

const (
	rtcSignalMaxBody      = 64 << 10
	rtcSignalMaxID        = 128
	rtcSignalMaxSDP       = 32 << 10
	rtcSignalMaxCandidate = 2048
	rtcSignalMaxDetail    = 512
	rtcSignalCallWait     = 10 * time.Second
)

// rtcICECandidate is one trickle ICE candidate (RFC 8838 candidate attributes, camelCase JSON as the rest of the
// preview wire).
type rtcICECandidate struct {
	Candidate        string  `json:"candidate"`
	SDPMid           string  `json:"sdp_mid,omitempty"`
	SDPMLineIndex    *uint16 `json:"sdp_mline_index,omitempty"`
	UsernameFragment string  `json:"username_fragment,omitempty"`
}

// RTCICECandidate is one trickle ICE candidate of a signaling payload.
type RTCICECandidate = rtcICECandidate

// rtcDegrade is the explicit fallback instruction to the Phase 1 CDP stream.
type rtcDegrade struct {
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// RTCDegrade is the explicit fallback instruction carried by a degrade payload.
type RTCDegrade = rtcDegrade

// rtcSignal is one versioned WebRTC signaling envelope bound to a preview session and tab. Epoch and generation are
// positive and strictly monotonic per session (lexicographically), so stale offer/answer/candidate/degrade frames
// are rejected by the state machine without changing the transport.
type rtcSignal struct {
	Version    int              `json:"version"`
	Kind       string           `json:"kind"`
	Session    string           `json:"session"`
	Tab        string           `json:"tab"`
	Epoch      uint64           `json:"epoch"`
	Generation uint64           `json:"generation"`
	SDP        string           `json:"sdp,omitempty"`
	Candidate  *rtcICECandidate `json:"candidate,omitempty"`
	Degrade    *rtcDegrade      `json:"degrade,omitempty"`
}

// RTCSignal is one versioned WebRTC signaling envelope bound to a preview session and tab.
type RTCSignal = rtcSignal

// rtcSignalResponse is the hub's routing decision for one signaling envelope.
type rtcSignalResponse struct {
	OK         bool   `json:"ok"`
	Transport  string `json:"transport"`
	Fallback   string `json:"fallback,omitempty"`
	Routed     bool   `json:"routed"`
	Epoch      uint64 `json:"epoch"`
	Generation uint64 `json:"generation"`
}

// RTCSignalResponse is the hub's routing decision for one signaling envelope.
type RTCSignalResponse = rtcSignalResponse

// rtcTransportDecision is the transport negotiated for one hub/node pair.
type rtcTransportDecision struct {
	Transport string
	Fallback  string
	Routed    bool
}

// RTCTransportDecision is the transport negotiated for one hub/node pair.
type RTCTransportDecision = rtcTransportDecision

// ParseRTCSignal decodes and validates one signaling envelope. Unknown JSON fields are ignored so a newer peer's
// additive fields stay readable; a future version, unknown kind, missing session/tab binding, zero epoch or
// generation and kind-specific shape errors fail closed.
func ParseRTCSignal(raw []byte) (RTCSignal, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return RTCSignal{}, errors.New("empty signaling payload")
	}
	var sig RTCSignal
	if err := json.Unmarshal(raw, &sig); err != nil {
		return RTCSignal{}, errors.New("invalid signaling JSON")
	}
	if err := ValidateRTCSignal(sig); err != nil {
		return RTCSignal{}, err
	}
	return sig, nil
}

// ValidateRTCSignal checks one decoded signaling envelope.
func ValidateRTCSignal(sig RTCSignal) error {
	if sig.Version != RTCSignalVersion {
		return fmt.Errorf("unsupported signaling version %d", sig.Version)
	}
	if err := validateRTCBinding("session", sig.Session); err != nil {
		return err
	}
	if err := validateRTCBinding("tab", sig.Tab); err != nil {
		return err
	}
	if sig.Epoch == 0 || sig.Generation == 0 {
		return errors.New("epoch and generation must be positive")
	}
	switch sig.Kind {
	case RTCSignalOffer, RTCSignalAnswer:
		if sig.Candidate != nil || sig.Degrade != nil {
			return fmt.Errorf("%s must not carry candidate or degrade", sig.Kind)
		}
		if strings.TrimSpace(sig.SDP) == "" {
			return fmt.Errorf("%s requires sdp", sig.Kind)
		}
		if len(sig.SDP) > rtcSignalMaxSDP {
			return errors.New("sdp is too large")
		}
	case RTCSignalCandidate:
		if sig.SDP != "" || sig.Degrade != nil {
			return errors.New("candidate must not carry sdp or degrade")
		}
		if sig.Candidate == nil {
			return errors.New("candidate requires candidate")
		}
		if err := validateRTCCandidate(*sig.Candidate); err != nil {
			return err
		}
	case RTCSignalDegrade:
		if sig.SDP != "" || sig.Candidate != nil || sig.Degrade == nil {
			return errors.New("degrade requires degrade and no sdp or candidate")
		}
		if !validRTCFallbackReason(sig.Degrade.Reason) {
			return fmt.Errorf("unknown fallback reason %q", sig.Degrade.Reason)
		}
		if len(sig.Degrade.Detail) > rtcSignalMaxDetail {
			return errors.New("degrade detail is too large")
		}
	default:
		return fmt.Errorf("unknown signaling kind %q", sig.Kind)
	}
	return nil
}

func validateRTCBinding(name, v string) error {
	if v == "" {
		return fmt.Errorf("%s is required", name)
	}
	if len(v) > rtcSignalMaxID {
		return fmt.Errorf("%s is too long", name)
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':' {
			continue
		}
		return fmt.Errorf("%s contains an invalid character", name)
	}
	return nil
}

func validateRTCCandidate(c rtcICECandidate) error {
	if strings.TrimSpace(c.Candidate) == "" {
		return errors.New("candidate requires a candidate string")
	}
	if len(c.Candidate) > rtcSignalMaxCandidate {
		return errors.New("candidate is too large")
	}
	if !printableRTCString(c.Candidate) || !printableRTCString(c.SDPMid) || !printableRTCString(c.UsernameFragment) {
		return errors.New("candidate contains a control character")
	}
	if len(c.SDPMid) > 64 || len(c.UsernameFragment) > 256 {
		return errors.New("candidate attributes are too large")
	}
	if c.SDPMLineIndex != nil && *c.SDPMLineIndex > 255 {
		return errors.New("candidate sdp_mline_index is out of range")
	}
	return nil
}

func printableRTCString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func validRTCFallbackReason(reason string) bool {
	switch reason {
	case RTCFallbackCapabilityAbsent, RTCFallbackICETimeout, RTCFallbackError, RTCFallbackUnsupported:
		return true
	}
	return false
}

// LiveNodeInfo applies the live screen-share module switch to a node's cached handshake. preview_webrtc_v1 is
// routable only while the module is on: a manager that publishes the modules marker and omits the module flag makes
// routing treat the capability as withdrawn, while an older manager without the marker leaves the node's
// announced capabilities untouched. The input capability slice is not mutated, so turning the module back on
// restores routing without a reconnect.
func LiveNodeInfo(info NodeInfo, state taskcaps.ModuleState) NodeInfo {
	if !slices.Contains(info.Capabilities, nodeproto.PreviewWebRTCV1) {
		return info
	}
	if !state.SwitchKnown() || state.SwitchAllowed(previewScreenShareModule, "") {
		return info
	}
	info.Capabilities = slices.DeleteFunc(slices.Clone(info.Capabilities), func(capability string) bool {
		return capability == nodeproto.PreviewWebRTCV1
	})
	return info
}

// NegotiateRTCTransport chooses the preview transport for one hub/node pair. An old hub has no signaling route and
// keeps CDP even when the node announces PreviewWebRTCV1; a node without PreviewWebRTCV1 is never called and
// degrades to the Phase 1 CDP stream without an error. Only a hub and a node that both support WebRTC negotiate it.
func NegotiateRTCTransport(hubSupportsRTC bool, nodeCaps []string) RTCTransportDecision {
	if !hubSupportsRTC {
		return RTCTransportDecision{Transport: RTCTransportCDP, Fallback: RTCFallbackHubLegacy}
	}
	if !slices.Contains(nodeCaps, nodeproto.PreviewWebRTCV1) {
		return RTCTransportDecision{Transport: RTCTransportCDP, Fallback: RTCFallbackCapabilityAbsent}
	}
	return RTCTransportDecision{Transport: RTCTransportWebRTC, Routed: true}
}

// previewRTCSignal validates and routes one WebRTC signaling envelope for a preview session
// (POST /api/v1/machines/{mid}/preview/rtc/signal). Only the owner's own signed-in full devices may signal:
// deps.UserDeviceWrite is the same predicate as /open-url and URL previews, so agent, extension, pairing,
// unscoped, read-only and other-device credentials, and a missing predicate, fail closed before the body is read.
// A node without PreviewWebRTCV1 is never called and receives a clean CDP fallback response instead of an error.
// The handler is stateless: it validates and routes (or answers CDP fallback) without holding an RTCMachine or
// enforcing the timeout and stale-signal rules at runtime yet.
func previewRTCSignal(deps Deps) func(http.ResponseWriter, *http.Request, Machine) {
	return func(w http.ResponseWriter, r *http.Request, m Machine) {
		if deps.UserDeviceWrite == nil || !deps.UserDeviceWrite(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only your own signed-in devices can signal a preview"))
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, rtcSignalMaxBody))
		if err != nil {
			writeBodyErr(w, err, errors.New("a WebRTC signaling JSON object is required"))
			return
		}
		sig, err := ParseRTCSignal(raw)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		decision := NegotiateRTCTransport(true, m.Info().Capabilities)
		if decision.Transport != RTCTransportWebRTC {
			writeRTCSignalResponse(w, RTCSignalResponse{
				OK: true, Transport: decision.Transport, Fallback: decision.Fallback, Routed: false,
				Epoch: sig.Epoch, Generation: sig.Generation,
			})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), rtcSignalCallWait)
		defer cancel()
		var out json.RawMessage
		if err := m.Call(ctx, RTCMethodSignal, sig, &out); err != nil {
			deps.CallErr(w, r, err)
			return
		}
		if len(out) > 0 && string(out) != "null" {
			writeRawJSON(w, out)
			return
		}
		writeRTCSignalResponse(w, RTCSignalResponse{
			OK: true, Transport: RTCTransportWebRTC, Routed: true,
			Epoch: sig.Epoch, Generation: sig.Generation,
		})
	}
}

func writeRTCSignalResponse(w http.ResponseWriter, resp RTCSignalResponse) {
	body, err := json.Marshal(resp)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, errors.New("could not encode signaling response"))
		return
	}
	writeRawJSON(w, body)
}
