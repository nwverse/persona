package nodeproto

// PreviewWebRTCV1 is the additive, opt-in capability for the remote browser's WebRTC media path (RFC #51948
// Track B): a capable node accepts preview.rtc.signal frames (offer, answer, trickle ICE candidate and degrade)
// bound to a preview session and tab, and the hub routes signaling only to a node that announces it. Older nodes
// omit the capability and stay on the Phase 1 CDP stream without any error; an older hub ignores the unknown
// capability and never sends signaling. The capability is optional and never becomes part of Required.
//
// The constant stays out of the global Announced list because the capability depends on the node's optional
// screen-share module: a node adds PreviewWebRTCV1 in node.info only when that module is compiled in, active at
// runtime and its per-node media service implements the node's preview.rtc.signal port. A build without the
// module, or a node whose module the hub switched off, never advertises a capability it cannot serve.
const PreviewWebRTCV1 = "preview_webrtc_v1"

// PreviewRTCSignalVersion is the version of the preview WebRTC signaling envelope this code reads and writes. A
// different version fails closed instead of guessing the shape.
const PreviewRTCSignalVersion = 1

// PreviewRTCBindingMaxBytes is the maximum byte length of a preview session or tab binding in signaling envelopes
// and preview.open.
const PreviewRTCBindingMaxBytes = 128

// ValidatePreviewRTCBinding validates one preview signaling binding (session or tab): non-empty, at most 128 bytes
// and limited to ASCII letters, digits, '-', '_', '.' and ':'. The returned error names the field and never echoes
// the raw value, so callers can return it without leaking an untrusted binding.
func ValidatePreviewRTCBinding(name, value string) error {
	if value == "" {
		return previewRTCBindingError{message: name + " is required"}
	}
	if len(value) > PreviewRTCBindingMaxBytes {
		return previewRTCBindingError{message: name + " is too long"}
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':' {
			continue
		}
		return previewRTCBindingError{message: name + " contains an invalid character"}
	}
	return nil
}

// previewRTCBindingError keeps the node contract package free of imports while returning static messages.
type previewRTCBindingError struct{ message string }

func (e previewRTCBindingError) Error() string { return e.message }

// PreviewRTCSignalKind is the closed set of signaling envelope kinds accepted by preview.rtc.signal.
type PreviewRTCSignalKind string

const (
	PreviewRTCSignalOffer     PreviewRTCSignalKind = "offer"
	PreviewRTCSignalAnswer    PreviewRTCSignalKind = "answer"
	PreviewRTCSignalCandidate PreviewRTCSignalKind = "candidate"
	PreviewRTCSignalDegrade   PreviewRTCSignalKind = "degrade"
)

// PreviewRTCSignalKinds are the values PreviewRTCSignal.Kind may take.
var PreviewRTCSignalKinds = []PreviewRTCSignalKind{
	PreviewRTCSignalOffer, PreviewRTCSignalAnswer, PreviewRTCSignalCandidate, PreviewRTCSignalDegrade,
}

// Valid reports whether k is a known signaling envelope kind.
func (k PreviewRTCSignalKind) Valid() bool { return oneOf(k, PreviewRTCSignalKinds) }

// Preview transport fallback reasons shared by signaling and the node fallback state machine.
const (
	PreviewRTCFallbackCapabilityAbsent = "capability_absent"
	PreviewRTCFallbackICETimeout       = "ice_timeout"
	PreviewRTCFallbackError            = "error"
	PreviewRTCFallbackUnsupported      = "unsupported"
	PreviewRTCFallbackHubLegacy        = "hub_legacy"
)

// Preview transport names. States are a closed set ordered only forward:
// idle < connecting < webrtc < degraded_cdp < closed.
const (
	PreviewRTCTransportWebRTC = "webrtc"
	PreviewRTCTransportCDP    = "cdp"
)

// PreviewRTCState is the closed set of preview transport states.
type PreviewRTCState string

const (
	PreviewRTCStateIdle        PreviewRTCState = "idle"
	PreviewRTCStateConnecting  PreviewRTCState = "connecting"
	PreviewRTCStateWebRTC      PreviewRTCState = "webrtc"
	PreviewRTCStateDegradedCDP PreviewRTCState = "degraded_cdp"
	PreviewRTCStateClosed      PreviewRTCState = "closed"
)

// PreviewRTCStates are the values PreviewRTCSignalResult.State may take.
var PreviewRTCStates = []PreviewRTCState{
	PreviewRTCStateIdle, PreviewRTCStateConnecting, PreviewRTCStateWebRTC,
	PreviewRTCStateDegradedCDP, PreviewRTCStateClosed,
}

// Valid reports whether s is a known preview transport state.
func (s PreviewRTCState) Valid() bool { return oneOf(s, PreviewRTCStates) }

// PreviewRTCICECandidate is one trickle ICE candidate (RFC 8838 candidate attributes, camelCase JSON as the rest
// of the preview wire).
type PreviewRTCICECandidate struct {
	Candidate        string  `json:"candidate"`
	SDPMid           string  `json:"sdp_mid,omitempty"`
	SDPMLineIndex    *uint16 `json:"sdp_mline_index,omitempty"`
	UsernameFragment string  `json:"username_fragment,omitempty"`
}

// PreviewRTCDegrade is the explicit fallback instruction to the Phase 1 CDP stream.
type PreviewRTCDegrade struct {
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// PreviewRTCSignal is one versioned WebRTC signaling envelope bound to a preview session and tab. Epoch and
// generation are positive and strictly monotonic per session (lexicographically), so stale offer/answer/
// candidate/degrade frames are rejected without changing the transport. Unknown additive JSON fields are
// ignored when decoding so a newer peer's additions stay readable.
type PreviewRTCSignal struct {
	Version    int                     `json:"version"`
	Kind       PreviewRTCSignalKind    `json:"kind"`
	Session    string                  `json:"session"`
	Tab        string                  `json:"tab"`
	Epoch      uint64                  `json:"epoch"`
	Generation uint64                  `json:"generation"`
	SDP        string                  `json:"sdp,omitempty"`
	Candidate  *PreviewRTCICECandidate `json:"candidate,omitempty"`
	Degrade    *PreviewRTCDegrade      `json:"degrade,omitempty"`
}

// PreviewRTCSignalResult is the node's structured reply to one signaling envelope. OK and Accepted are separate:
// a stale envelope is a successful RPC with Accepted false and the unchanged transport state, while an invalid
// envelope returns a structured rpc.Error instead of a result.
type PreviewRTCSignalResult struct {
	OK         bool                     `json:"ok"`
	Accepted   bool                     `json:"accepted"`
	State      PreviewRTCState          `json:"state"`
	Transport  string                   `json:"transport"`
	Fallback   string                   `json:"fallback,omitempty"`
	Epoch      uint64                   `json:"epoch"`
	Generation uint64                   `json:"generation"`
	AnswerSDP  string                   `json:"answer_sdp,omitempty"`
	Candidates []PreviewRTCICECandidate `json:"candidates,omitempty"`
}

// PreviewInputEvent is one validated preview input or control event carried by the WebRTC DataChannel. Its JSON
// shape matches the preview stream's web-to-node message schema so both input paths share one validation and
// dispatch contract; Kind uses the same "t" field as the preview stream. resize is mapped to the preview tab's
// size event; degrade and heartbeat are transport-level control events validated here and dispatched with the
// same parity path as pointer, key, text and navigation input.
// PreviewInputEventKind is the closed set of preview input and control event kinds carried by the DataChannel.
type PreviewInputEventKind string

const (
	PreviewInputEventMouse        PreviewInputEventKind = "mouse"
	PreviewInputEventWheel        PreviewInputEventKind = "wheel"
	PreviewInputEventKey          PreviewInputEventKind = "key"
	PreviewInputEventText         PreviewInputEventKind = "text"
	PreviewInputEventCmd          PreviewInputEventKind = "cmd"
	PreviewInputEventNav          PreviewInputEventKind = "nav"
	PreviewInputEventReload       PreviewInputEventKind = "reload"
	PreviewInputEventBack         PreviewInputEventKind = "back"
	PreviewInputEventForward      PreviewInputEventKind = "forward"
	PreviewInputEventSelectChoose PreviewInputEventKind = "select_choose"
	PreviewInputEventSelectClose  PreviewInputEventKind = "select_close"
	PreviewInputEventDialog       PreviewInputEventKind = "dialog"
	PreviewInputEventResize       PreviewInputEventKind = "resize"
	PreviewInputEventDegrade      PreviewInputEventKind = "degrade"
	PreviewInputEventHeartbeat    PreviewInputEventKind = "heartbeat"
)

// PreviewInputEventKinds are the values PreviewInputEvent.Kind may take.
var PreviewInputEventKinds = []PreviewInputEventKind{
	PreviewInputEventMouse, PreviewInputEventWheel, PreviewInputEventKey, PreviewInputEventText,
	PreviewInputEventCmd, PreviewInputEventNav, PreviewInputEventReload, PreviewInputEventBack,
	PreviewInputEventForward, PreviewInputEventSelectChoose, PreviewInputEventSelectClose,
	PreviewInputEventDialog, PreviewInputEventResize, PreviewInputEventDegrade, PreviewInputEventHeartbeat,
}

// Valid reports whether k is a known preview input/control event kind.
func (k PreviewInputEventKind) Valid() bool { return oneOf(k, PreviewInputEventKinds) }

// PreviewInputEventType is the closed set of mouse/key action types carried by PreviewInputEvent.Type.
type PreviewInputEventType string

const (
	PreviewInputActionDown PreviewInputEventType = "down"
	PreviewInputActionUp   PreviewInputEventType = "up"
	PreviewInputActionMove PreviewInputEventType = "move"
)

// PreviewInputEventTypes are the values PreviewInputEvent.Type may take.
var PreviewInputEventTypes = []PreviewInputEventType{
	PreviewInputActionDown, PreviewInputActionUp, PreviewInputActionMove,
}

// Valid reports whether t is a known input action type.
func (t PreviewInputEventType) Valid() bool { return oneOf(t, PreviewInputEventTypes) }

type PreviewInputEvent struct {
	Kind     PreviewInputEventKind `json:"t"`
	Type     PreviewInputEventType `json:"type,omitempty"`
	X        float64               `json:"x,omitempty"`
	Y        float64               `json:"y,omitempty"`
	Button   string                `json:"button,omitempty"`
	Buttons  int                   `json:"buttons,omitempty"`
	Clicks   int                   `json:"clicks,omitempty"`
	Mods     int                   `json:"mods,omitempty"`
	DX       float64               `json:"dx,omitempty"`
	DY       float64               `json:"dy,omitempty"`
	Key      string                `json:"key,omitempty"`
	Code     string                `json:"code,omitempty"`
	KeyCode  int                   `json:"key_code,omitempty"`
	Location int                   `json:"location,omitempty"`
	Repeat   bool                  `json:"repeat,omitempty"`
	Text     string                `json:"text,omitempty"`
	URL      string                `json:"url,omitempty"`
	W        int                   `json:"w,omitempty"`
	H        int                   `json:"h,omitempty"`
	DPR      float64               `json:"dpr,omitempty"`
	Mobile   bool                  `json:"mobile,omitempty"`
	Seq      uint32                `json:"seq,omitempty"`
	ID       uint32                `json:"id,omitempty"`
	Full     bool                  `json:"full,omitempty"`
	On       bool                  `json:"on,omitempty"`
	Accept   bool                  `json:"accept,omitempty"`
	Name     string                `json:"name,omitempty"`
	Select   bool                  `json:"select,omitempty"`
	PNG      bool                  `json:"png,omitempty"`
	Index    *int                  `json:"index,omitempty"`
	Reason   string                `json:"reason,omitempty"`
	Detail   string                `json:"detail,omitempty"`
}
