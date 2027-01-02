package nodescreen

import (
	"bytes"
	"testing"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

func BenchmarkRTCVideoQueueOffer(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"Frame64KiB", 64 << 10},
		{"Frame256KiB", 256 << 10},
	} {
		b.Run(tc.name, func(b *testing.B) {
			frame := screenport.PreviewVideoFrame{
				JPEG:   bytes.Repeat([]byte{0xab}, tc.size),
				Width:  1280,
				Height: 720,
			}
			queue := newRTCVideoQueue(rtcVideoQueueFrames)
			for i := 0; i < rtcVideoQueueFrames; i++ {
				if !queue.Offer(frame) {
					b.Fatal("queue refused prefill offer")
				}
			}
			b.ReportAllocs()
			b.SetBytes(int64(tc.size))
			for b.Loop() {
				if !queue.Offer(frame) {
					b.Fatal("queue refused offer")
				}
			}
		})
	}
}
