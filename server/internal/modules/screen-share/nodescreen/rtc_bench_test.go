package nodescreen

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// These benchmarks compare the WebRTC DataChannel input path (versioned text/binary frame decode, validation and
// bridge enqueue) with the existing CDP preview stream input path (4-byte length + kind frame, JSON decode into
// previewIn, mouse sequence assignment and the tab's mutex/wake enqueue). Both paths enqueue one mouse-down event
// per iteration into the same bounded mutex-protected queue shape so the comparison is directly reproducible with
// `go test -bench=. -benchmem ./internal/modules/screen-share/nodescreen/...`.

var benchMouseJSON = []byte(`{"t":"mouse","type":"down","x":10,"y":20,"button":"left","buttons":1,"clicks":1}`)

// benchRTCBridge is a minimal PreviewInputBridge that models the preview tab's post queue without a running event
// loop: the counter and queue are bounded so b.N iterations do not grow memory.
type benchRTCBridge struct {
	mu    sync.Mutex
	q     []nodeproto.PreviewInputEvent
	wake  chan struct{}
	count atomic.Uint64
}

func newBenchRTCBridge() *benchRTCBridge {
	return &benchRTCBridge{q: make([]nodeproto.PreviewInputEvent, 0, 1024), wake: make(chan struct{}, 1)}
}

func (b *benchRTCBridge) DeliverPreviewInput(_ string, _ string, ev nodeproto.PreviewInputEvent) error {
	if ev.Kind == "mouse" {
		ev.Seq = uint32(b.count.Add(1))
	}
	b.mu.Lock()
	if len(b.q) >= cap(b.q) {
		b.q = b.q[:0]
	}
	b.q = append(b.q, ev)
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
	return nil
}

func (b *benchRTCBridge) BindPreviewRTCPeer(string, string, func()) (func(), error) {
	return func() {}, nil
}

func (b *benchRTCBridge) HasPreviewTab(string, string) bool { return true }

// benchCDPPreviewIn is the subset of previewTab's previewIn decoded on the existing CDP web input path.
type benchCDPPreviewIn struct {
	T        string  `json:"t"`
	Type     string  `json:"type"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Button   string  `json:"button"`
	Buttons  int     `json:"buttons"`
	Clicks   int     `json:"clicks"`
	Mods     int     `json:"mods"`
	Sequence uint64  `json:"-"`
}

type benchCDPQueue struct {
	mu    sync.Mutex
	q     []benchCDPPreviewIn
	wake  chan struct{}
	seq   atomic.Uint64
	frame []byte
	br    *bufio.Reader
	cr    *bytes.Reader
}

func newBenchCDPQueue(payload []byte) *benchCDPQueue {
	frame := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(frame, uint32(len(payload)+1))
	frame[4] = 't'
	copy(frame[5:], payload)
	return &benchCDPQueue{
		q:     make([]benchCDPPreviewIn, 0, 1024),
		wake:  make(chan struct{}, 1),
		frame: frame,
		cr:    bytes.NewReader(frame),
		br:    bufio.NewReader(bytes.NewReader(frame)),
	}
}

func (b *benchCDPQueue) enqueue() {
	b.cr.Reset(b.frame)
	b.br.Reset(b.cr)
	var head [4]byte
	if _, err := io.ReadFull(b.br, head[:]); err != nil {
		panic(err)
	}
	n := binary.BigEndian.Uint32(head[:])
	if n == 0 || n > 1<<20 {
		panic("benchmark cdp frame length out of range")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(b.br, buf); err != nil {
		panic(err)
	}
	if buf[0] != 't' {
		return
	}
	var in benchCDPPreviewIn
	if json.Unmarshal(buf[1:], &in) != nil || in.T == "" {
		return
	}
	if in.T == "mouse" {
		in.Sequence = b.seq.Add(1)
	}
	b.mu.Lock()
	if len(b.q) >= cap(b.q) {
		b.q = b.q[:0]
	}
	b.q = append(b.q, in)
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func BenchmarkRTCDataChannelInputEnqueue(b *testing.B) {
	mouse := nodeproto.PreviewInputEvent{Kind: "mouse", Type: "down", X: 10, Y: 20, Button: "left", Buttons: 1, Clicks: 1}
	binaryFrame, err := encodeRTCDataChannelBinary(mouse)
	if err != nil {
		b.Fatal(err)
	}
	cdp := newBenchCDPQueue(benchMouseJSON)
	rtc := newBenchRTCBridge()

	b.Run("cdp_preview_frame", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			cdp.enqueue()
		}
	})
	b.Run("datachannel_text_frame", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			ev, err := decodeRTCDataChannelMessage(rtcDataChannelInput, true, benchMouseJSON)
			if err != nil {
				b.Fatal(err)
			}
			if err := dispatchRTCDataChannelEvent(rtc, "bench", "tab-1", ev); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("datachannel_binary_frame", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			ev, err := decodeRTCDataChannelMessage(rtcDataChannelInput, false, binaryFrame)
			if err != nil {
				b.Fatal(err)
			}
			if err := dispatchRTCDataChannelEvent(rtc, "bench", "tab-1", ev); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkRTCDataChannelFrameCodec(b *testing.B) {
	mouse := nodeproto.PreviewInputEvent{Kind: "mouse", Type: "down", X: 10, Y: 20, Button: "left", Buttons: 1, Clicks: 1}
	binaryFrame, err := encodeRTCDataChannelBinary(mouse)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("text_validate", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := decodeRTCDataChannelMessage(rtcDataChannelInput, true, benchMouseJSON); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("binary_encode", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := encodeRTCDataChannelBinary(mouse); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("binary_decode", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := decodeRTCDataChannelMessage(rtcDataChannelInput, false, binaryFrame); err != nil {
				b.Fatal(err)
			}
		}
	})
}
