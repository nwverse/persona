package nodeproto

// Hub-relayed model gateway streams (#52666, docs/protocol/protocol.md "Hub-relayed model gateways (model.relay.*)"):
// a remote node whose provider/channel opts into hub relay opens a dedicated stream (internal/streams) over its
// existing authenticated link to the manager, carrying HTTP/1.1 + SSE requests to the manager's controlled reverse
// proxy. The node never passes an arbitrary host, IP, port or URL: it names only the managed provider/channel
// identifier, and the manager resolves the authoritative upstream Base URL, proxy/no_proxy transport, and scope check
// from its own stored provider configuration.

// ModelRelay is the node capability (node.info, Announced) and the manager feature (NodeInfoQuery.ManagerFeatures)
// for hub-relayed model gateway streams: a node with it runs a local loopback reverse proxy for providers marked
// RelayViaHub and dials model.relay.dial; a manager with it answers model.relay.dial and terminates model-* streams
// into a controlled reverse proxy for authorized providers.
const ModelRelay = "model_relay_v1"

// MethodModelRelayDial is the node -> manager RPC that opens one hub-relayed model stream.
const MethodModelRelayDial = "model.relay.dial"

// ModelRelayMethodPrefix is the reserved RPC method prefix for model relay. Generic relays (Devices.Call /
// Devices.CallNode) and hub-relayed notifications must reject any method under this prefix.
const ModelRelayMethodPrefix = "model.relay."

// ModelStreamPrefix starts every hub-relayed model stream's id on streams.Mux. The manager terminates events of such a
// stream itself and never forwards them to the hub; hub-relayed events naming this prefix are dropped.
const (
	ModelStreamPrefix          = "model-"
	ModelStreamInitiatorPrefix = ModelStreamPrefix + "n"
)

// ModelStreamVersion is the only stream version model relay uses: directional EOF (half-close), matching
// devicewire.PortStreamHalfCloseV1 / NetStreamVersion so HTTP/1.1 request/response framing and cancellation work
// cleanly over streams.Mux.
const ModelStreamVersion = 1

// Limits for hub-relayed model streams, independent of net_tunnel_v1 (16/64) and forwarded port previews so a remote
// node can run concurrent Agents, subagents and SSE streams simultaneously.
const (
	ModelRelayMaxStreamsPerComputer = 64
	ModelRelayMaxStreams            = 256
	ModelRelayDialWaitSeconds       = 20
)

// ModelRelayCode explains why a model.relay.dial request was refused or cut.
type ModelRelayCode string

const (
	ModelRelayCodeBadRequest  ModelRelayCode = "model_relay_bad_request"
	ModelRelayCodePending     ModelRelayCode = "model_relay_pending"
	ModelRelayCodeForbidden   ModelRelayCode = "model_relay_forbidden"
	ModelRelayCodeNotFound    ModelRelayCode = "model_relay_not_found"
	ModelRelayCodeNotEnabled  ModelRelayCode = "model_relay_not_enabled"
	ModelRelayCodeLimit       ModelRelayCode = "model_relay_limit"
	ModelRelayCodeOutdated    ModelRelayCode = "model_relay_outdated"
	ModelRelayCodeFailed      ModelRelayCode = "model_relay_failed"
	ModelRelayCodeUnavailable ModelRelayCode = "model_relay_unavailable"
)

// ModelStreamID names one hub-relayed model stream on the node↔manager link (ModelStreamInitiatorPrefix…).
type ModelStreamID string

// ModelRelayBodyEncoding is the closed set of hop-by-hop request body encodings negotiated between the node's
// loopback ModelRelayProxy and the manager's modelRelayHost (#53158).
//
// Wire representation is a plain JSON string (`""` omitted for none, `"gzip"` for gzip). Any unrecognized non-empty
// value from a newer peer must be parsed through ParseModelRelayBodyEncoding, which maps it to
// ModelRelayBodyEncodingUnknown so callers handle unknown future encodings explicitly instead of accepting or
// misclassifying them.
type ModelRelayBodyEncoding string

const (
	// ModelRelayBodyEncodingNone means no hop-by-hop request body compression (plain passthrough).
	ModelRelayBodyEncodingNone ModelRelayBodyEncoding = ""
	// ModelRelayBodyEncodingGzip identifies hop-by-hop gzip request body compression across the model-* stream.
	ModelRelayBodyEncodingGzip ModelRelayBodyEncoding = "gzip"
	// ModelRelayBodyEncodingUnknown represents any non-empty encoding value not recognized by this build.
	ModelRelayBodyEncodingUnknown ModelRelayBodyEncoding = "unknown"

	// ModelRelayBodyEncodingHeader is the internal hop-by-hop HTTP header carrying the negotiated encoding across
	// the node -> manager stream. The manager always strips it before forwarding to any upstream gateway.
	ModelRelayBodyEncodingHeader = "X-Persona-Model-Relay-Encoding"
)

// ModelRelayBodyEncodings lists the concrete negotiated encodings this build understands (excluding None and Unknown).
var ModelRelayBodyEncodings = []ModelRelayBodyEncoding{
	ModelRelayBodyEncodingGzip,
}

// Valid reports whether e is a known concrete hop-by-hop body encoding supported by this build.
func (e ModelRelayBodyEncoding) Valid() bool {
	return oneOf(e, ModelRelayBodyEncodings)
}

// ParseModelRelayBodyEncoding normalizes a raw wire or header value into the closed ModelRelayBodyEncoding set.
// Empty/whitespace-only input maps to ModelRelayBodyEncodingNone (ok=true); supported encodings map to their canonical
// constant (ok=true); any other value maps to ModelRelayBodyEncodingUnknown (ok=false).
func ParseModelRelayBodyEncoding(raw string) (ModelRelayBodyEncoding, bool) {
	// Trim ASCII whitespace and lowercase without importing strings (the contract package imports nothing).
	start, end := 0, len(raw)
	for start < end && isASCIIWhitespace(raw[start]) {
		start++
	}
	for end > start && isASCIIWhitespace(raw[end-1]) {
		end--
	}
	if start == end {
		return ModelRelayBodyEncodingNone, true
	}
	trimmed := raw[start:end]
	if asciiEqualFold(trimmed, string(ModelRelayBodyEncodingGzip)) {
		return ModelRelayBodyEncodingGzip, true
	}
	return ModelRelayBodyEncodingUnknown, false
}

// Normalize maps a wire-decoded ModelRelayBodyEncoding into the closed set: empty stays ModelRelayBodyEncodingNone,
// supported encodings keep their constant, and any unrecognized value becomes ModelRelayBodyEncodingUnknown.
func (e ModelRelayBodyEncoding) Normalize() ModelRelayBodyEncoding {
	parsed, _ := ParseModelRelayBodyEncoding(string(e))
	return parsed
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// ModelRelayDial asks the manager to open one HTTP/1.1 stream to the authoritative upstream of Provider on behalf of
// the connection's machine. ID names the stream the asking node opened on its Mux before calling; it must start with
// ModelStreamInitiatorPrefix. Provider is the logical managed launcher/alias name (never a host, IP, port or URL).
// StreamVersion must be ModelStreamVersion. RequestBodyEncodings lists optional hop-by-hop encodings the node can apply
// to large uncompressed request bodies on this stream; older managers ignore it.
type ModelRelayDial struct {
	ID                   ModelStreamID            `json:"id"`
	Provider             string                   `json:"provider"`
	StreamVersion        int                      `json:"stream_version"`
	RequestBodyEncodings []ModelRelayBodyEncoding `json:"request_body_encodings,omitempty"`
}

// ModelRelayDialReply confirms that the manager accepted the stream and started serving HTTP/1.1 on it.
// AcceptedBodyEncoding names the hop-by-hop request body encoding chosen from the node's RequestBodyEncodings
// (ModelRelayBodyEncodingNone / omitted when the manager does not support or did not select hop-by-hop compression).
type ModelRelayDialReply struct {
	StreamVersion        int                    `json:"stream_version"`
	AcceptedBodyEncoding ModelRelayBodyEncoding `json:"accepted_body_encoding,omitempty"`
}
