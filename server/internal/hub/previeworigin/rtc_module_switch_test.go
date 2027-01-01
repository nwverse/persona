package previeworigin_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func rtcModuleState(features []string) taskcaps.ModuleState {
	return taskcaps.NewModuleState(true, nil, features, taskcaps.ModulesAnnounced(features))
}

func rtcLiveMux(cached []string, state func() taskcaps.ModuleState, node *rtcNode) *http.ServeMux {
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
						info := previeworigin.NodeInfo{Protocol: 1, Version: "test", Capabilities: append([]string(nil), cached...)}
						return previeworigin.LiveNodeInfo(info, state())
					},
					Call: node.call,
				})
			}
		},
		Grant:           func(http.ResponseWriter, *http.Request) {},
		Full:            func(*http.Request) bool { return true },
		UserDeviceWrite: func(*http.Request) bool { return true },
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

func decodeRTCSignalResponse(t *testing.T, rec *httptest.ResponseRecorder) previeworigin.RTCSignalResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var got previeworigin.RTCSignalResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("response %q: %v", rec.Body.String(), err)
	}
	return got
}

// At connect time the hub can hold a node.info that announced preview_webrtc_v1 before the handoff node.configure
// disables screen-share. Routing must apply the live module switch and choose the CDP fallback without calling the
// node; an older manager without the modules marker leaves the node's capability intact.
func TestRTCSignalConnectTimeScreenShareDisableFallsBackToCDP(t *testing.T) {
	cached := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	node := &rtcNode{}
	mux := rtcLiveMux(cached, func() taskcaps.ModuleState { return rtcModuleState([]string{"modules"}) }, node)
	got := decodeRTCSignalResponse(t, rtcPost(t, mux, validRTCOffer))
	if !got.OK || got.Transport != previeworigin.RTCTransportCDP || got.Fallback != previeworigin.RTCFallbackCapabilityAbsent || got.Routed {
		t.Fatalf("disabled screen-share response = %+v, want cdp capability_absent routed=false", got)
	}
	if len(node.calls) != 0 {
		t.Fatalf("disabled screen-share reached the node: %+v", node.calls)
	}
	if !slices.Equal(cached, []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}) {
		t.Fatalf("cached node.info capabilities were mutated: %v", cached)
	}

	legacyNode := &rtcNode{}
	legacyMux := rtcLiveMux(cached, func() taskcaps.ModuleState { return rtcModuleState(nil) }, legacyNode)
	got = decodeRTCSignalResponse(t, rtcPost(t, legacyMux, validRTCOffer))
	if !got.OK || !got.Routed || got.Transport != previeworigin.RTCTransportWebRTC || got.Fallback != "" {
		t.Fatalf("legacy manager response = %+v, want routed webrtc", got)
	}
	if len(legacyNode.calls) != 1 || legacyNode.calls[0].method != previeworigin.RTCMethodSignal {
		t.Fatalf("legacy manager node calls = %+v, want one %s", legacyNode.calls, previeworigin.RTCMethodSignal)
	}
	if previeworigin.PreviewScreenShareModuleFeature != "module.screen-share" {
		t.Fatalf("PreviewScreenShareModuleFeature = %q", previeworigin.PreviewScreenShareModuleFeature)
	}
}

// A runtime screen-share switch updates hub routing without waiting for a new node.info: disabling answers the CDP
// fallback and never reaches the node, and re-enabling routes again from the untouched cached handshake.
func TestRTCSignalRuntimeScreenShareSwitchUpdatesRouting(t *testing.T) {
	cached := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	features := []string{"modules", "module.screen-share"}
	node := &rtcNode{reply: json.RawMessage(`{"ok":true,"transport":"webrtc","routed":true,"epoch":1,"generation":1}`)}
	mux := rtcLiveMux(cached, func() taskcaps.ModuleState { return rtcModuleState(features) }, node)

	got := decodeRTCSignalResponse(t, rtcPost(t, mux, validRTCOffer))
	if !got.OK || !got.Routed || got.Transport != previeworigin.RTCTransportWebRTC {
		t.Fatalf("enabled screen-share response = %+v, want routed webrtc", got)
	}
	if len(node.calls) != 1 {
		t.Fatalf("enabled screen-share node calls = %d, want 1", len(node.calls))
	}

	features = []string{"modules"}
	got = decodeRTCSignalResponse(t, rtcPost(t, mux, validRTCOffer))
	if !got.OK || got.Routed || got.Transport != previeworigin.RTCTransportCDP || got.Fallback != previeworigin.RTCFallbackCapabilityAbsent {
		t.Fatalf("runtime disabled response = %+v, want cdp capability_absent", got)
	}
	if len(node.calls) != 1 {
		t.Fatalf("runtime disabled screen-share reached the node: %d calls", len(node.calls))
	}

	features = []string{"modules", "module.screen-share"}
	got = decodeRTCSignalResponse(t, rtcPost(t, mux, validRTCOffer))
	if !got.OK || !got.Routed || got.Transport != previeworigin.RTCTransportWebRTC {
		t.Fatalf("re-enabled screen-share response = %+v, want routed webrtc", got)
	}
	if len(node.calls) != 2 {
		t.Fatalf("re-enabled screen-share node calls = %d, want 2", len(node.calls))
	}
}

// Requests racing a live module switch must never observe a corrupted or failed routing decision.
func TestRTCSignalConcurrentScreenShareSwitch(t *testing.T) {
	cached := []string{nodeproto.Preview, nodeproto.PreviewWebRTCV1}
	var mu sync.RWMutex
	features := []string{"modules", "module.screen-share"}
	node := &rtcNode{reply: json.RawMessage(`{"ok":true,"transport":"webrtc","routed":true,"epoch":1,"generation":1}`)}
	mux := rtcLiveMux(cached, func() taskcaps.ModuleState {
		mu.RLock()
		current := slices.Clone(features)
		mu.RUnlock()
		return rtcModuleState(current)
	}, node)

	stop := make(chan struct{})
	var toggler sync.WaitGroup
	toggler.Add(1)
	go func() {
		defer toggler.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			mu.Lock()
			if i%2 == 0 {
				features = []string{"modules"}
			} else {
				features = []string{"modules", "module.screen-share"}
			}
			mu.Unlock()
		}
	}()
	defer func() {
		close(stop)
		toggler.Wait()
	}()
	for i := 0; i < 100; i++ {
		rec := rtcPost(t, mux, validRTCOffer)
		got := decodeRTCSignalResponse(t, rec)
		if !got.OK {
			t.Fatalf("request %d during module switch = %+v", i, got)
		}
		if got.Routed {
			if got.Transport != previeworigin.RTCTransportWebRTC || got.Fallback != "" {
				t.Fatalf("request %d routed response = %+v", i, got)
			}
		} else if got.Transport != previeworigin.RTCTransportCDP || got.Fallback != previeworigin.RTCFallbackCapabilityAbsent {
			t.Fatalf("request %d fallback response = %+v", i, got)
		}
	}
}
