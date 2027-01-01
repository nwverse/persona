package local

import (
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// The typed video frame side of the preview tab bridge: each captured JPEG frame is offered to every WebRTC video
// track bound to the producing tab. Delivery mirrors the input bridge: tabs are addressed by (session, tab), a
// closed tab unregisters its sinks, and a sink must accept a frame without blocking the tab's event loop. The bridge
// speaks only the contract frame type, so this execution package never imports internal/node/screenport; the node's
// host adapter exposes it through the PreviewVideoFrameBridge port.

// BindPreviewVideoFrameSink binds a frame sink callback to an active preview tab. An unknown or closed tab fails
// closed and the returned release unregisters the callback when the peer closes first.
func (b *previewInputBridge) BindPreviewVideoFrameSink(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, deliver func(nodeproto.PreviewVideoFrame)) (release func(), err error) {
	if deliver == nil {
		return nil, errors.New("preview video frame sink is required")
	}
	key := previewTabKey{session: session, tab: tab}
	b.mu.Lock()
	if b.tabs[key] == nil {
		b.mu.Unlock()
		return nil, errPreviewTabNotFound
	}
	b.nextVideo++
	id := b.nextVideo
	sinks := b.videoSinks[key]
	if sinks == nil {
		sinks = map[uint64]func(nodeproto.PreviewVideoFrame){}
		b.videoSinks[key] = sinks
	}
	sinks[id] = deliver
	b.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			b.mu.Lock()
			if current := b.videoSinks[key]; current != nil {
				delete(current, id)
				if len(current) == 0 {
					delete(b.videoSinks, key)
				}
			}
			b.mu.Unlock()
		})
	}
	return release, nil
}

// deliverPreviewVideoFrame offers one captured frame to every sink bound to the active tab. Sinks are copied under
// the bridge lock and invoked outside it so a slow sink can never block tab registration or close.
func (b *previewInputBridge) deliverPreviewVideoFrame(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, frame nodeproto.PreviewVideoFrame) {
	key := previewTabKey{session: session, tab: tab}
	b.mu.Lock()
	current := b.videoSinks[key]
	if len(current) == 0 {
		b.mu.Unlock()
		return
	}
	sinks := make([]func(nodeproto.PreviewVideoFrame), 0, len(current))
	for _, sink := range current {
		sinks = append(sinks, sink)
	}
	b.mu.Unlock()
	for _, sink := range sinks {
		sink(frame)
	}
}

// deliverVideoFrame hands one JPEG preview picture to the WebRTC video sinks bound to this tab, if any. The caller
// owns img before this call and must not mutate it afterwards; sinks treat the bytes as read-only.
func (t *previewTab) deliverVideoFrame(w, h uint16, img []byte) {
	if t.bridge == nil || len(img) == 0 {
		return
	}
	t.bridge.deliverPreviewVideoFrame(t.streamID, t.tabID, nodeproto.PreviewVideoFrame{
		JPEG: img, Width: int(w), Height: int(h),
	})
}

// BindPreviewVideoFrameSink binds a video frame callback to an active preview tab. Together with HasPreviewTab,
// Hosts satisfies the node's screenport.PreviewVideoFrameBridge port structurally without importing it.
func (h *Hosts) BindPreviewVideoFrameSink(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, deliver func(nodeproto.PreviewVideoFrame)) (func(), error) {
	return h.inputBridge().BindPreviewVideoFrameSink(session, tab, deliver)
}
