package nodescreen

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

type fakeRTCVideoEncoder struct {
	mu        sync.Mutex
	writes    []string
	writeGate chan struct{}
	entered   chan struct{}
	enteredOn sync.Once
	writeErr  error
	samples   chan rtcVideoSample
	sampleEnd sync.Once
	err       error
	done      chan struct{}
	closeOnce sync.Once
	closed    atomic.Int32
}

func newFakeRTCVideoEncoder() *fakeRTCVideoEncoder {
	return &fakeRTCVideoEncoder{
		samples: make(chan rtcVideoSample, 8),
		done:    make(chan struct{}),
	}
}

func (e *fakeRTCVideoEncoder) WriteFrame(frame screenport.PreviewVideoFrame) error {
	if e.entered != nil {
		e.enteredOn.Do(func() { close(e.entered) })
	}
	if e.writeGate != nil {
		select {
		case <-e.writeGate:
		case <-e.done:
			return errRTCVideoEncoderStopped
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.writeErr != nil {
		return e.writeErr
	}
	e.writes = append(e.writes, string(frame.JPEG))
	return nil
}

func (e *fakeRTCVideoEncoder) Samples() <-chan rtcVideoSample { return e.samples }

func (e *fakeRTCVideoEncoder) Err() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.err
}

// stop closes the sample stream with err as the terminal error, simulating an encoder that exited unexpectedly.
func (e *fakeRTCVideoEncoder) stop(err error) {
	e.mu.Lock()
	if e.err == nil {
		e.err = err
	}
	e.mu.Unlock()
	e.sampleEnd.Do(func() { close(e.samples) })
}

func (e *fakeRTCVideoEncoder) Close() error {
	e.closeOnce.Do(func() {
		e.closed.Add(1)
		close(e.done)
		e.sampleEnd.Do(func() { close(e.samples) })
	})
	return nil
}

func (e *fakeRTCVideoEncoder) written() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.writes...)
}

func videoTestFrame(tag byte, size int) screenport.PreviewVideoFrame {
	jpeg := make([]byte, size)
	for i := range jpeg {
		jpeg[i] = tag
	}
	return screenport.PreviewVideoFrame{JPEG: jpeg, Width: 640, Height: 480}
}

func TestRTCVideoQueueDropsOldestWhenFull(t *testing.T) {
	q := newRTCVideoQueue(2)
	first, second := videoTestFrame(1, 4), videoTestFrame(2, 4)
	if !q.Offer(first) || !q.Offer(second) {
		t.Fatal("queue refused offers before capacity")
	}
	if q.Dropped() != 0 || q.Len() != 2 {
		t.Fatalf("before overflow: dropped=%d len=%d, want 0/2", q.Dropped(), q.Len())
	}
	thirdCopy := videoTestFrame(3, 4)
	if !q.Offer(thirdCopy) {
		t.Fatal("queue refused overflow offer")
	}
	thirdCopy.JPEG[0] = 9 // Offer must copy frame bytes.
	if q.Dropped() != 1 || q.Len() != 2 {
		t.Fatalf("after overflow: dropped=%d len=%d, want 1/2", q.Dropped(), q.Len())
	}
	frame, ok := q.Take()
	if !ok || frame.JPEG[0] != 2 || frame.Width != 640 || frame.Height != 480 {
		t.Fatalf("first take = %+v/%v, want second frame copy", frame, ok)
	}
	frame, ok = q.Take()
	if !ok || frame.JPEG[0] != 3 {
		t.Fatalf("second take = %+v/%v, want third frame copy", frame, ok)
	}
	if q.Len() != 0 {
		t.Fatalf("queue length after drain = %d, want 0", q.Len())
	}

	// Take on an empty queue waits for Close and then reports closed.
	result := make(chan bool, 1)
	go func() {
		_, ok := q.Take()
		result <- ok
	}()
	q.Close()
	select {
	case ok := <-result:
		if ok {
			t.Fatal("Take after Close returned a frame")
		}
	case <-time.After(time.Second):
		t.Fatal("Take did not wake on Close")
	}
	if q.Offer(first) {
		t.Fatal("Offer after Close was accepted")
	}
	q.Close() // idempotent
}

func TestRTCVideoTrackDropOldestBackpressure(t *testing.T) {
	encoder := newFakeRTCVideoEncoder()
	encoder.writeGate = make(chan struct{})
	encoder.entered = make(chan struct{})
	var failed atomic.Int32
	var failErr atomic.Value
	track, err := newRTCVideoTrack(rtcVideoConfig{QueueFrames: 2}, encoder, func([]byte, time.Duration) error { return nil }, func(err error) {
		failed.Add(1)
		failErr.Store(err)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer track.Close()

	track.DeliverPreviewVideoFrame(videoTestFrame(1, 4))
	select {
	case <-encoder.entered:
	case <-time.After(time.Second):
		t.Fatal("encoder did not receive the first frame")
	}
	// The writer is blocked in WriteFrame(frame 1); the queue keeps only the newest two frames.
	for tag := byte(2); tag <= 5; tag++ {
		track.DeliverPreviewVideoFrame(videoTestFrame(tag, 4))
	}
	if got := track.dropped(); got != 2 {
		t.Fatalf("dropped frames = %d, want 2", got)
	}
	if got := track.queue.Len(); got != 2 {
		t.Fatalf("queued frames = %d, want 2", got)
	}
	close(encoder.writeGate)
	eventually(t, "encoder receives the newest three frames in order", func() bool {
		writes := encoder.written()
		return len(writes) == 3 &&
			writes[0] == string([]byte{1, 1, 1, 1}) &&
			writes[1] == string([]byte{4, 4, 4, 4}) &&
			writes[2] == string([]byte{5, 5, 5, 5})
	})
	if failed.Load() != 0 {
		t.Fatalf("unexpected failure: %v", failErr.Load())
	}
}

func TestRTCVideoTrackForwardsSamplesAndClosesCleanly(t *testing.T) {
	encoder := newFakeRTCVideoEncoder()
	var mu sync.Mutex
	var samples []string
	var durations []time.Duration
	track, err := newRTCVideoTrack(defaultRTCVideoConfig(), encoder, func(data []byte, d time.Duration) error {
		mu.Lock()
		samples = append(samples, string(data))
		durations = append(durations, d)
		mu.Unlock()
		return nil
	}, func(error) { t.Error("clean track reported a failure") })
	if err != nil {
		t.Fatal(err)
	}
	encoder.samples <- rtcVideoSample{Data: []byte{0, 0, 0, 1, 0x65}, Duration: 20 * time.Millisecond}
	eventually(t, "sample forwarded", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(samples) == 1
	})
	mu.Lock()
	if samples[0] != string([]byte{0, 0, 0, 1, 0x65}) || durations[0] != 20*time.Millisecond {
		t.Fatalf("forwarded sample = %v / %v", []byte(samples[0]), durations[0])
	}
	mu.Unlock()
	if err := track.Close(); err != nil {
		t.Fatal(err)
	}
	if err := track.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if encoder.closed.Load() != 1 {
		t.Fatalf("encoder closed %d times, want 1", encoder.closed.Load())
	}
	if track.failure() != nil {
		t.Fatalf("track failure = %v, want nil after clean close", track.failure())
	}
	track.DeliverPreviewVideoFrame(videoTestFrame(7, 4))
	if got := track.dropped(); got != 0 {
		t.Fatalf("frame delivered after Close counted as dropped=%d", got)
	}
}

func TestRTCVideoTrackEncoderFailureIsReportedOnce(t *testing.T) {
	encoder := newFakeRTCVideoEncoder()
	failures := make(chan error, 4)
	track, err := newRTCVideoTrack(defaultRTCVideoConfig(), encoder, func([]byte, time.Duration) error { return nil }, func(err error) {
		failures <- err
	})
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("encoder exited")
	encoder.stop(boom)
	select {
	case got := <-failures:
		if !errors.Is(got, boom) {
			t.Fatalf("failure = %v, want %v", got, boom)
		}
	case <-time.After(time.Second):
		t.Fatal("encoder exit was not reported")
	}
	select {
	case extra := <-failures:
		t.Fatalf("failure reported twice: %v", extra)
	case <-time.After(30 * time.Millisecond):
	}
	if err := track.Close(); err != nil {
		t.Fatal(err)
	}
	if track.failure() == nil {
		t.Fatal("track lost its terminal failure")
	}
}

func TestRTCVideoTrackWriteErrorFallsBack(t *testing.T) {
	encoder := newFakeRTCVideoEncoder()
	encoder.writeErr = errors.New("broken pipe")
	failures := make(chan error, 1)
	track, err := newRTCVideoTrack(defaultRTCVideoConfig(), encoder, func([]byte, time.Duration) error { return nil }, func(err error) {
		failures <- err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer track.Close()
	track.DeliverPreviewVideoFrame(videoTestFrame(1, 4))
	select {
	case err := <-failures:
		if err == nil || !strings.Contains(err.Error(), "broken pipe") {
			t.Fatalf("failure = %v, want broken pipe", err)
		}
	case <-time.After(time.Second):
		t.Fatal("write error was not reported")
	}
}

func TestRTCVideoTrackSampleTooLargeFallsBack(t *testing.T) {
	encoder := newFakeRTCVideoEncoder()
	failures := make(chan error, 1)
	track, err := newRTCVideoTrack(rtcVideoConfig{MaxSampleBytes: 8}, encoder, func([]byte, time.Duration) error { return nil }, func(err error) {
		failures <- err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer track.Close()
	encoder.samples <- rtcVideoSample{Data: make([]byte, 9)}
	select {
	case err := <-failures:
		if !errors.Is(err, errRTCVideoSampleTooLarge) {
			t.Fatalf("failure = %v, want sample-too-large", err)
		}
	case <-time.After(time.Second):
		t.Fatal("oversized sample was not rejected")
	}
}

func TestRTCVideoTrackRejectsInvalidFramesAndConcurrentClose(t *testing.T) {
	encoder := newFakeRTCVideoEncoder()
	encoder.writeGate = make(chan struct{})
	track, err := newRTCVideoTrack(rtcVideoConfig{MaxFrameBytes: 8, QueueFrames: 2}, encoder, func([]byte, time.Duration) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	track.DeliverPreviewVideoFrame(screenport.PreviewVideoFrame{JPEG: nil, Width: 1, Height: 1})
	track.DeliverPreviewVideoFrame(screenport.PreviewVideoFrame{JPEG: []byte{1}, Width: 0, Height: 1})
	track.DeliverPreviewVideoFrame(screenport.PreviewVideoFrame{JPEG: make([]byte, 9), Width: 1, Height: 1})
	if got := track.dropped(); got != 3 {
		t.Fatalf("invalid frames counted = %d, want 3", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(tag byte) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				track.DeliverPreviewVideoFrame(videoTestFrame(tag, 4))
			}
		}(byte(i))
	}
	done := make(chan struct{})
	go func() {
		_ = track.Close()
		close(done)
	}()
	wg.Wait()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close deadlocked with concurrent deliveries")
	}
}

func TestRTCOfferAcceptsVideo(t *testing.T) {
	for _, tc := range []struct {
		name string
		sdp  string
		want bool
	}{
		{"no media", "v=0\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n", false},
		{"video recvonly", "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly\r\n", true},
		{"video sendrecv", "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendrecv\r\n", true},
		{"video default direction", "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=mid:0\r\n", true},
		{"video sendonly", "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendonly\r\n", false},
		{"video inactive", "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=inactive\r\n", false},
		{"video then sendonly after audio", "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=sendrecv\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendonly\r\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rtcOfferAcceptsVideo(tc.sdp); got != tc.want {
				t.Fatalf("rtcOfferAcceptsVideo(%q) = %t, want %t", tc.sdp, got, tc.want)
			}
		})
	}
}
