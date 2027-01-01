package nodescreen

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

// The OS-agnostic preview WebRTC video track. The track owns the Pion H.264 TrackLocalStaticSample, a bounded
// drop-oldest frame queue and the fallback signalling; platform files select and start the encoder behind
// rtcVideoEncoder (Linux probes VAAPI, NVENC and libx264 in rtc_linux.go; macOS probes VideoToolbox and libx264 in
// rtc_darwin.go; other platforms keep the CDP fallback). When the encoder fails or exits unexpectedly the track
// reports the failure once so the peer degrades one-way to the CDP stream.

const (
	rtcVideoMaxWidth       = 1280
	rtcVideoMaxHeight      = 720
	rtcVideoFPS            = 30
	rtcVideoBitrateKbps    = 2500
	rtcVideoQueueFrames    = 2
	rtcVideoMaxFrameBytes  = 4 << 20
	rtcVideoMaxSampleBytes = 2 << 20
	rtcVideoSampleBuffer   = 2

	rtcVideoTrackID  = "video"
	rtcVideoStreamID = "preview"
)

var (
	errRTCVideoUnsupported     = errors.New("no preview H.264 encoder is available")
	errRTCVideoEncoderStopped  = errors.New("preview H.264 encoder stopped unexpectedly")
	errRTCVideoSampleTooLarge  = errors.New("preview H.264 sample exceeds the size limit")
	errRTCVideoEncoderRejected = errors.New("preview video encoder rejected the frame")
)

// rtcVideoConfig bounds one preview video track's resolution, frame rate, bitrate, queue and memory use.
type rtcVideoConfig struct {
	MaxWidth       int
	MaxHeight      int
	FPS            int
	BitrateKbps    int
	QueueFrames    int
	MaxFrameBytes  int
	MaxSampleBytes int
}

func defaultRTCVideoConfig() rtcVideoConfig {
	return rtcVideoConfig{
		MaxWidth:       rtcVideoMaxWidth,
		MaxHeight:      rtcVideoMaxHeight,
		FPS:            rtcVideoFPS,
		BitrateKbps:    rtcVideoBitrateKbps,
		QueueFrames:    rtcVideoQueueFrames,
		MaxFrameBytes:  rtcVideoMaxFrameBytes,
		MaxSampleBytes: rtcVideoMaxSampleBytes,
	}
}

func (c rtcVideoConfig) normalized() rtcVideoConfig {
	def := defaultRTCVideoConfig()
	if c.MaxWidth <= 0 {
		c.MaxWidth = def.MaxWidth
	}
	if c.MaxHeight <= 0 {
		c.MaxHeight = def.MaxHeight
	}
	if c.FPS <= 0 {
		c.FPS = def.FPS
	}
	if c.BitrateKbps <= 0 {
		c.BitrateKbps = def.BitrateKbps
	}
	if c.QueueFrames <= 0 {
		c.QueueFrames = def.QueueFrames
	}
	if c.MaxFrameBytes <= 0 {
		c.MaxFrameBytes = def.MaxFrameBytes
	}
	if c.MaxSampleBytes <= 0 {
		c.MaxSampleBytes = def.MaxSampleBytes
	}
	return c
}

// Preview video encoder kinds selected by the platform probe. CDP keeps the existing stream fallback when no
// hardware or software encoder passes the host probe.
const (
	rtcVideoEncoderVAAPI        = "vaapi"
	rtcVideoEncoderNVENC        = "nvenc"
	rtcVideoEncoderVideoToolbox = "videotoolbox"
	rtcVideoEncoderLibX264      = "libx264"
	rtcVideoEncoderCDP          = "cdp"
)

// rtcVideoEncoderStart starts one encoder for the selected host encoder.
type rtcVideoEncoderStart func(ctx context.Context) (rtcVideoEncoder, error)

// rtcVideoEncoderSelection is one probe result: the chosen kind and its starter, or CDP fallback with no starter.
type rtcVideoEncoderSelection struct {
	Kind  string
	Start rtcVideoEncoderStart
}

// rtcVideoSelector selects the platform encoder for cfg, cached by the platform probe.
type rtcVideoSelector func(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection

// rtcVideoSample is one encoded H.264 Annex B access unit and its presentation duration.
type rtcVideoSample struct {
	Data     []byte
	Duration time.Duration
}

// rtcVideoEncoder is one running H.264 encoder for the preview video track. Platform implementations supply it:
// Linux and macOS wrap FFmpeg (with the macOS probe preferring hardware VideoToolbox over software libx264).
type rtcVideoEncoder interface {
	// WriteFrame writes one JPEG frame to the encoder input, blocking under encoder backpressure. It returns an
	// error once the encoder has stopped or rejected the frame.
	WriteFrame(frame screenport.PreviewVideoFrame) error
	// Samples delivers encoded H.264 Annex B access units in order until the encoder stops.
	Samples() <-chan rtcVideoSample
	// Err reports why the encoder stopped after Samples closes; nil when it was closed locally.
	Err() error
	// Close stops the encoder and waits until its process or platform resources are released. Idempotent.
	Close() error
}

// rtcVideoQueue is a bounded drop-oldest queue of preview frames. Offer never blocks; when the queue is full the
// oldest frame is dropped so memory and latency stay bounded under a slow encoder.
type rtcVideoQueue struct {
	mu        sync.Mutex
	frames    []screenport.PreviewVideoFrame
	capacity  int
	wake      chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
	dropped   atomic.Uint64
}

func newRTCVideoQueue(capacity int) *rtcVideoQueue {
	if capacity <= 0 {
		capacity = 1
	}
	return &rtcVideoQueue{
		capacity: capacity,
		wake:     make(chan struct{}, 1),
		closed:   make(chan struct{}),
	}
}

// Offer queues a frame copy. It returns false after Close and drops the oldest queued frame when full, counting the
// drop.
func (q *rtcVideoQueue) Offer(frame screenport.PreviewVideoFrame) bool {
	copied := frame
	if len(frame.JPEG) > 0 {
		copied.JPEG = append([]byte(nil), frame.JPEG...)
	}
	q.mu.Lock()
	if q.isClosedLocked() {
		q.mu.Unlock()
		return false
	}
	for len(q.frames) >= q.capacity {
		q.frames = q.frames[1:]
		q.dropped.Add(1)
	}
	q.frames = append(q.frames, copied)
	select {
	case q.wake <- struct{}{}:
	default:
	}
	q.mu.Unlock()
	return true
}

func (q *rtcVideoQueue) isClosedLocked() bool {
	select {
	case <-q.closed:
		return true
	default:
		return false
	}
}

// Take waits for the oldest queued frame, or returns false once the queue is closed.
func (q *rtcVideoQueue) Take() (screenport.PreviewVideoFrame, bool) {
	for {
		q.mu.Lock()
		if q.isClosedLocked() {
			q.mu.Unlock()
			return screenport.PreviewVideoFrame{}, false
		}
		if len(q.frames) > 0 {
			frame := q.frames[0]
			q.frames = q.frames[1:]
			q.mu.Unlock()
			return frame, true
		}
		q.mu.Unlock()
		select {
		case <-q.wake:
		case <-q.closed:
			return screenport.PreviewVideoFrame{}, false
		}
	}
}

// Close closes the queue, clears its retained frames and wakes a waiting Take. Idempotent.
func (q *rtcVideoQueue) Close() {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		q.frames = nil
		close(q.closed)
		q.mu.Unlock()
	})
}

func (q *rtcVideoQueue) Dropped() uint64 { return q.dropped.Load() }

func (q *rtcVideoQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.frames)
}

// rtcVideoTrack is the per-peer preview video track: it receives captured preview frames, feeds the selected
// encoder through a bounded drop-oldest queue and writes encoded H.264 samples to the Pion track.
type rtcVideoTrack struct {
	cfg     rtcVideoConfig
	encoder rtcVideoEncoder
	track   *webrtc.TrackLocalStaticSample
	queue   *rtcVideoQueue

	writeSample func(data []byte, duration time.Duration) error
	onFail      func(error)

	closing   atomic.Bool
	closeOnce sync.Once
	failOnce  sync.Once
	invalid   atomic.Uint64
	failErr   atomic.Value // error

	writerDone chan struct{}
	relayDone  chan struct{}
}

// rtcVideoCodecCapability is the H.264 capability advertised by the preview track: constrained baseline level 3.1,
// 90 kHz clock and packetization-mode=1 so browsers decode it with the standard RTP payloader.
func rtcVideoCodecCapability() webrtc.RTPCodecCapability {
	return webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}
}

func newRTCVideoTrack(cfg rtcVideoConfig, encoder rtcVideoEncoder, writeSample func(data []byte, duration time.Duration) error, onFail func(error)) (*rtcVideoTrack, error) {
	cfg = cfg.normalized()
	local, err := webrtc.NewTrackLocalStaticSample(rtcVideoCodecCapability(), rtcVideoTrackID, rtcVideoStreamID)
	if err != nil {
		return nil, err
	}
	if writeSample == nil {
		writeSample = func(data []byte, duration time.Duration) error {
			return local.WriteSample(media.Sample{Data: data, Duration: duration})
		}
	}
	t := &rtcVideoTrack{
		cfg:         cfg,
		encoder:     encoder,
		track:       local,
		queue:       newRTCVideoQueue(cfg.QueueFrames),
		writeSample: writeSample,
		onFail:      onFail,
		writerDone:  make(chan struct{}),
		relayDone:   make(chan struct{}),
	}
	go t.writeLoop()
	go t.relaySamples()
	return t, nil
}

// DeliverPreviewVideoFrame implements screenport.PreviewVideoFrameSink. It never blocks: oversized or invalid frames
// are dropped and a full queue drops its oldest frame.
func (t *rtcVideoTrack) DeliverPreviewVideoFrame(frame screenport.PreviewVideoFrame) {
	if t.closing.Load() {
		return
	}
	if len(frame.JPEG) == 0 || frame.Width <= 0 || frame.Height <= 0 || len(frame.JPEG) > t.cfg.MaxFrameBytes {
		t.invalid.Add(1)
		return
	}
	t.queue.Offer(frame)
}

// localTrack is the Pion track attached to the peer connection.
func (t *rtcVideoTrack) localTrack() *webrtc.TrackLocalStaticSample { return t.track }

func (t *rtcVideoTrack) dropped() uint64 { return t.queue.Dropped() + t.invalid.Load() }

func (t *rtcVideoTrack) failure() error {
	if err, ok := t.failErr.Load().(error); ok {
		return err
	}
	return nil
}

func (t *rtcVideoTrack) fail(err error) {
	if err == nil {
		return
	}
	t.failOnce.Do(func() {
		t.failErr.Store(err)
		if t.onFail != nil {
			t.onFail(err)
		}
	})
}

func (t *rtcVideoTrack) writeLoop() {
	defer close(t.writerDone)
	for {
		frame, ok := t.queue.Take()
		if !ok {
			return
		}
		if t.closing.Load() {
			return
		}
		if err := t.encoder.WriteFrame(frame); err != nil {
			if !t.closing.Load() {
				t.fail(err)
			}
			return
		}
	}
}

func (t *rtcVideoTrack) relaySamples() {
	defer close(t.relayDone)
	for sample := range t.encoder.Samples() {
		if t.closing.Load() {
			return
		}
		if len(sample.Data) == 0 {
			continue
		}
		if len(sample.Data) > t.cfg.MaxSampleBytes {
			t.fail(errRTCVideoSampleTooLarge)
			return
		}
		duration := sample.Duration
		if duration <= 0 {
			duration = time.Second / time.Duration(t.cfg.FPS)
		}
		if err := t.writeSample(sample.Data, duration); err != nil {
			if !t.closing.Load() {
				t.fail(err)
			}
			return
		}
	}
	if t.closing.Load() {
		return
	}
	err := t.encoder.Err()
	if err == nil {
		err = errRTCVideoEncoderStopped
	}
	t.fail(err)
}

// Close stops the encoder, closes the queue and waits for both track goroutines. Idempotent.
func (t *rtcVideoTrack) Close() error {
	t.closeOnce.Do(func() {
		t.closing.Store(true)
		t.queue.Close()
		if t.encoder != nil {
			_ = t.encoder.Close()
		}
		<-t.writerDone
		<-t.relayDone
	})
	return nil
}

// rtcOfferAcceptsVideo reports whether a remote SDP offer contains a video media section that can receive our
// media (recvonly, sendrecv or no explicit direction, which defaults to sendrecv).
func rtcOfferAcceptsVideo(sdp string) bool {
	inVideo := false
	hasVideo := false
	canReceive := false
	accepted := false
	flush := func() {
		if inVideo && hasVideo && canReceive {
			accepted = true
		}
	}
	for _, raw := range strings.Split(sdp, "\n") {
		raw = strings.TrimSuffix(raw, "\r")
		if strings.HasPrefix(raw, "m=") {
			flush()
			inVideo = strings.HasPrefix(raw, "m=video ")
			hasVideo = inVideo
			canReceive = inVideo
			continue
		}
		if !inVideo {
			continue
		}
		switch raw {
		case "a=sendonly", "a=inactive":
			canReceive = false
		case "a=recvonly", "a=sendrecv":
			canReceive = true
		}
	}
	flush()
	return accepted
}
