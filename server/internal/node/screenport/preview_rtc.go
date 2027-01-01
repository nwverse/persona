package screenport

// Strong-typed seams for the remote browser preview's WebRTC signaling and DataChannel input bridge (RFC #51948
// Track B). The node core owns the active preview tabs and their single-threaded input queue; the
// optional screen-share module owns the node's WebRTC peer and validates DataChannel frames. The module reaches
// the tabs only through PreviewInputBridge and the core reaches the peer only through PreviewRTCSignaler, so the
// core never imports the module and a build without screen-share compiles without pion/webrtc. Nothing here
// degrades to map[string]any: signaling envelopes, results and input events are typed contract structs in
// internal/nodeproto and the Port callbacks use context.Context and standard Go types.

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// PreviewRTCSignalMethod is the node RPC that accepts one validated signaling envelope on a capable node.
	PreviewRTCSignalMethod = "preview.rtc.signal"
	// PreviewRTCConnectTimeout bounds how long the node peer may stay connecting before it falls back to the
	// Phase 1 CDP stream (RFC #51948: 4 s ICE/connect timeout).
	PreviewRTCConnectTimeout = 4 * time.Second
)

// PreviewRTCSignaler is an optional capability of a Media service: the node-side WebRTC peer behind
// preview.rtc.signal. Kept separate from Media so a build or test double that only serves the live screen does
// not have to provide it, and so the node only advertises preview_webrtc_v1 when its active media service
// implements it. ClosePreviewRTC closes one bound (session, tab) peer gracefully, and EndPreviewRTC tears down
// every peer; both are safe with no peers and repeated.
type PreviewRTCSignaler interface {
	// Signal applies one validated signaling envelope and returns the transport state after it.
	Signal(ctx context.Context, sig nodeproto.PreviewRTCSignal) (nodeproto.PreviewRTCSignalResult, error)
	// ClosePreviewRTC closes the peer bound to session and tab so a closed tab leaves no peer or candidate behind.
	ClosePreviewRTC(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID)
	// EndPreviewRTC closes every peer and releases its resources; idempotent.
	EndPreviewRTC()
}

// PreviewRTCAdmission is an optional capability of a Media service that fences signaling admission across a module
// disable or EndAll teardown. SetPreviewRTCActive(false) waits for in-flight admissions to finish and rejects new
// ones; SetPreviewRTCActive(true) reopens admission when the module turns back on. A Media without it keeps the
// stateless admission behavior.
type PreviewRTCAdmission interface {
	SetPreviewRTCActive(active bool)
}

// SetPreviewRTCActive updates m's preview signaling admission gate when m implements PreviewRTCAdmission.
func SetPreviewRTCActive(m Media, active bool) {
	if nilMedia(m) {
		return
	}
	if gate, ok := m.(PreviewRTCAdmission); ok {
		gate.SetPreviewRTCActive(active)
	}
}

// ApplyModuleSwitch applies one screen-share module switch snapshot atomically in the required order: on switch-off
// it fences preview signaling admission closed first, then tears down live screen links and the media service; on
// switch-on it reopens preview signaling admission. endLinks may be nil; a nil media is a no-op.
func ApplyModuleSwitch(on bool, endLinks func(), m Media) {
	if !on {
		SetPreviewRTCActive(m, false)
		if endLinks != nil {
			endLinks()
		}
		if !nilMedia(m) {
			m.EndAll()
		}
		return
	}
	SetPreviewRTCActive(m, true)
}

// PreviewInputBridge is the node core's active preview tab registry behind the screen-share module: it maps
// validated DataChannel input/control events to a tab's existing single-threaded event loop, binds the peer's
// close hook to tab lifetime, and reports whether a tab is active. Methods never block across Pion or network I/O.
type PreviewInputBridge interface {
	// DeliverPreviewInput dispatches one validated event to the active (session, tab) preview tab.
	DeliverPreviewInput(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, ev nodeproto.PreviewInputEvent) error
	// BindPreviewRTCPeer registers close to run when the (session, tab) tab closes; the returned release unregisters
	// it when the peer closes first. Binding an unknown or closed tab fails closed.
	BindPreviewRTCPeer(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, close func()) (release func(), err error)
	// HasPreviewTab reports whether the (session, tab) preview tab is active.
	HasPreviewTab(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID) bool
}

// PreviewInputBridgeHost is an optional capability of a Host: the node core's active preview tab bridge. Kept
// separate from Host so the interface width of Host stays unchanged and a Host that only serves live screens does
// not have to provide it.
type PreviewInputBridgeHost interface {
	PreviewInputBridge() PreviewInputBridge
}

// PreviewWebRTCSupported reports whether m is present and implements PreviewRTCSignaler. The node uses it when
// building node.info capabilities so preview_webrtc_v1 is announced only when the screen-share module is active
// and can serve preview.rtc.signal.
func PreviewWebRTCSupported(m Media) bool {
	if nilMedia(m) {
		return false
	}
	_, ok := m.(PreviewRTCSignaler)
	return ok
}

// PreviewRTCSignal forwards preview.rtc.signal to the module's signaling peer. With no media service (a build
// without the module or a node the hub switched off) or a media service without the optional signaller it answers
// a structured rpc.Error instead of panicking or accepting the signal.
func PreviewRTCSignal(m Media, ctx context.Context, sig nodeproto.PreviewRTCSignal) (nodeproto.PreviewRTCSignalResult, error) {
	if nilMedia(m) {
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "unavailable", Message: "preview WebRTC signaling needs the screen-share module"}
	}
	signaler, ok := m.(PreviewRTCSignaler)
	if !ok {
		return nodeproto.PreviewRTCSignalResult{}, &rpc.Error{Code: "unavailable", Message: "preview WebRTC signaling is not supported on this node"}
	}
	return signaler.Signal(ctx, sig)
}
