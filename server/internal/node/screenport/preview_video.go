package screenport

// Strong-typed seams for the preview WebRTC video track's frame source. The node core owns the active preview tabs
// and their CDP screencast output; the optional screen-share module owns the node's WebRTC peer and its H.264
// encoder. The module subscribes to frames of one bound (session, tab) tab through PreviewVideoFrameBridge and
// receives every captured picture as a typed PreviewVideoFrame, so the core never imports the module, a build
// without screen-share compiles without pion/webrtc, and nothing degrades to map[string]any.

import "github.com/nwverse/persona/server/internal/nodeproto"

// PreviewVideoFrame is the typed captured preview picture: JPEG bytes and the CSS pixel size they show. The shape
// lives in the contract package so the preview executor can emit frames without importing this port package; this
// alias gives the module the port's own name for the same type.
type PreviewVideoFrame = nodeproto.PreviewVideoFrame

// PreviewVideoFrameSink receives every captured frame of the (session, tab) tab it is bound to. DeliverPreviewVideoFrame
// runs on the preview tab's event loop and must not block; a slow sink keeps its own bounded queue and drops frames.
type PreviewVideoFrameSink interface {
	DeliverPreviewVideoFrame(frame PreviewVideoFrame)
}

// PreviewVideoFrameBridge is the node core's active preview tab frame source behind the screen-share module's
// WebRTC video track. Binding an unknown or closed tab fails closed, the returned release unregisters the sink when
// the peer closes first, and closing the tab unregisters every sink bound to it. The sink is passed as a plain
// function over the contract frame type so the core's preview executor can satisfy this interface structurally
// without importing this package.
type PreviewVideoFrameBridge interface {
	BindPreviewVideoFrameSink(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, deliver func(PreviewVideoFrame)) (release func(), err error)
	HasPreviewTab(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID) bool
}

// PreviewVideoFrameBridgeHost is an optional capability of a Host: the node core's active preview tab frame bridge.
// Kept separate from PreviewInputBridgeHost so a Host that only serves input does not have to provide video frames.
type PreviewVideoFrameBridgeHost interface {
	PreviewVideoFrameBridge() PreviewVideoFrameBridge
}
