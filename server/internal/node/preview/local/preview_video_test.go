package local

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

type previewVideoSinkRecorder struct {
	mu     sync.Mutex
	frames []nodeproto.PreviewVideoFrame
}

func (s *previewVideoSinkRecorder) deliver(frame nodeproto.PreviewVideoFrame) {
	copied := frame
	copied.JPEG = append([]byte(nil), frame.JPEG...)
	s.mu.Lock()
	s.frames = append(s.frames, copied)
	s.mu.Unlock()
}

func (s *previewVideoSinkRecorder) snapshot() []nodeproto.PreviewVideoFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]nodeproto.PreviewVideoFrame(nil), s.frames...)
}

func TestPreviewVideoFrameBridgeBindingAndDelivery(t *testing.T) {
	host := &Host{bridge: newPreviewInputBridge()}
	tab, _, _ := newBridgeTab(t, false, false)
	if _, err := host.bindPreviewTab("v1", "tab-1", tab); err != nil {
		t.Fatal(err)
	}
	first, second := &previewVideoSinkRecorder{}, &previewVideoSinkRecorder{}

	if _, err := host.bridge.BindPreviewVideoFrameSink("v1", "missing", first.deliver); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("bind unknown tab = %v, want not found", err)
	}
	if _, err := host.bridge.BindPreviewVideoFrameSink("v1", "tab-1", nil); err == nil {
		t.Fatal("nil frame sink accepted")
	}
	releaseFirst, err := host.bridge.BindPreviewVideoFrameSink("v1", "tab-1", first.deliver)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.bridge.BindPreviewVideoFrameSink("v1", "tab-1", second.deliver); err != nil {
		t.Fatal(err)
	}

	frame := []byte{0xff, 0xd8, 0xff, 0xd9}
	tab.deliverVideoFrame(600, 800, frame)
	for i, sink := range []*previewVideoSinkRecorder{first, second} {
		got := sink.snapshot()
		if len(got) != 1 || string(got[0].JPEG) != string(frame) || got[0].Width != 600 || got[0].Height != 800 {
			t.Fatalf("sink %d frames = %+v, want one 600x800 frame", i, got)
		}
	}

	releaseFirst()
	releaseFirst() // idempotent
	tab.deliverVideoFrame(600, 800, []byte{0xff, 0xd8, 1, 2, 0xff, 0xd9})
	if got := first.snapshot(); len(got) != 1 {
		t.Fatalf("released sink received %d frames, want 1", len(got))
	}
	if got := second.snapshot(); len(got) != 2 {
		t.Fatalf("remaining sink received %d frames, want 2", len(got))
	}

	// Closing the tab unregisters every remaining sink and rejects new bindings.
	tab.stopInputBridge()
	tab.deliverVideoFrame(600, 800, frame)
	if got := second.snapshot(); len(got) != 2 {
		t.Fatalf("closed tab delivered frames to %d count, want 2", len(got))
	}
	if _, err := host.bridge.BindPreviewVideoFrameSink("v1", "tab-1", first.deliver); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("bind after tab close = %v, want not found", err)
	}
	tab.stopInputBridge() // idempotent
}

func TestPreviewScreencastFrameDeliveredToVideoSink(t *testing.T) {
	host := &Host{bridge: newPreviewInputBridge()}
	tab, _, panel := newBridgeTab(t, false, false)
	if _, err := host.bindPreviewTab("v1", "tab-1", tab); err != nil {
		t.Fatal(err)
	}
	sink := &previewVideoSinkRecorder{}
	if _, err := host.bridge.BindPreviewVideoFrameSink("v1", "tab-1", sink.deliver); err != nil {
		t.Fatal(err)
	}
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3, 0xff, 0xd9}
	params, err := json.Marshal(map[string]any{
		"data":      base64.StdEncoding.EncodeToString(jpeg),
		"sessionId": 7,
		"metadata":  map[string]any{"deviceWidth": 600, "deviceHeight": 800},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gone := tab.event("Page.screencastFrame", params); gone {
		t.Fatal("screencast frame closed the tab")
	}
	got := sink.snapshot()
	if len(got) != 1 || string(got[0].JPEG) != string(jpeg) || got[0].Width != 600 || got[0].Height != 800 {
		t.Fatalf("delivered video frames = %+v, want the screencast JPEG at 600x800", got)
	}
	if panel.Len() == 0 {
		t.Fatal("screencast frame was not written to the CDP panel stream")
	}
}

func TestHostsVideoFrameBridgeAndConcurrentDelivery(t *testing.T) {
	var hosts Hosts
	bridge := hosts.inputBridge()
	if hosts.HasPreviewTab("v1", "tab-1") {
		t.Fatal("empty Hosts has an active preview tab")
	}
	emptySink := &previewVideoSinkRecorder{}
	if _, err := hosts.BindPreviewVideoFrameSink("v1", "tab-1", emptySink.deliver); !errors.Is(err, errPreviewTabNotFound) {
		t.Fatalf("BindPreviewVideoFrameSink on empty Hosts = %v, want not found", err)
	}
	tab, _, _ := newBridgeTab(t, false, false)
	if err := bridge.registerPreviewTab("v1", "tab-1", tab); err != nil {
		t.Fatal(err)
	}
	sink := &previewVideoSinkRecorder{}
	if _, err := hosts.BindPreviewVideoFrameSink("v1", "tab-1", sink.deliver); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			tab.deliverVideoFrame(600, 800, []byte{0xff, 0xd8, byte(i), 0xff, 0xd9})
		}
	}()
	bridge.mu.Lock()
	delete(bridge.videoSinks, previewTabKey{session: "v1", tab: "tab-1"})
	bridge.mu.Unlock()
	wg.Wait()
	if got := sink.snapshot(); len(got) > 100 {
		t.Fatalf("sink received %d frames, want at most 100", len(got))
	}
}
