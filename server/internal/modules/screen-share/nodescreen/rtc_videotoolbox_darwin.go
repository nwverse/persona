//go:build darwin

package nodescreen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

// FFmpeg-backed H.264 encoder for the macOS preview video track. The executable path comes from the fixed-path
// probe in rtc_darwin.go; the probe prefers hardware h264_videotoolbox and falls back to software libx264. Every
// process is spawned argv-only (never through a shell), in its own process group, with bounded stdout, stderr,
// frame, access-unit and bitrate limits, and is always signalled and reaped on teardown.

const (
	rtcDarwinProbeListMaxBytes = 128 << 10
	rtcDarwinProbeOutMaxBytes  = 1 << 20
	rtcDarwinStderrMaxBytes    = 4 << 10
	rtcDarwinWaitDelay         = 500 * time.Millisecond
	rtcDarwinCloseGrace        = 150 * time.Millisecond
)

// rtcDarwinFFmpegCommand builds the encoder process command. Production runs the fixed executable path with argv
// only and an empty environment; a test may replace it to run an in-process helper with the same lifecycle.
var rtcDarwinFFmpegCommand = func(path string, args []string) *exec.Cmd {
	cmd := exec.Command(path, args...)
	cmd.Env = []string{}
	return cmd
}

// rtcDarwinFFmpegArgs builds the argv passed to ffmpeg for kind. The dimensions, frame rate and bitrate are clamped
// so the encoder's memory, queue and network use stay bounded. A variable for tests.
var rtcDarwinFFmpegArgs = buildRTCDarwinFFmpegArgs

// rtcDarwinScaleFilter clamps the output to at most width by height and forces both output dimensions to even
// numbers at least 2, so odd viewports and odd capture sizes never reach an H.264 encoder that rejects odd sizes.
func rtcDarwinScaleFilter(width, height int) string {
	return fmt.Sprintf("scale='max(2,trunc(min(%d,iw)/2)*2)':'max(2,trunc(min(%d,ih)/2)*2)':force_original_aspect_ratio=decrease:force_divisible_by=2", width, height)
}

func buildRTCDarwinFFmpegArgs(kind string, cfg rtcVideoConfig) []string {
	cfg = cfg.normalized()
	width := rtcDarwinClampInt(cfg.MaxWidth, 64, 3840)
	height := rtcDarwinClampInt(cfg.MaxHeight, 64, 2400)
	fps := rtcDarwinClampInt(cfg.FPS, 1, 60)
	kbps := rtcDarwinClampInt(cfg.BitrateKbps, 100, 8000)
	bitrate := fmt.Sprintf("%dk", kbps)
	bufsize := fmt.Sprintf("%dk", kbps*2)
	scale := rtcDarwinScaleFilter(width, height)
	args := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-filter_threads", "1",
		"-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-framerate", strconv.Itoa(fps), "-i", "pipe:0",
		"-an", "-sn", "-dn",
	}
	switch kind {
	case rtcVideoEncoderVideoToolbox:
		args = append(args,
			"-vf", scale+",format=nv12",
			"-c:v", "h264_videotoolbox",
			"-realtime", "true", "-prio_speed", "true", "-allow_sw", "0",
		)
	default:
		args = append(args,
			"-vf", scale+",format=yuv420p",
			"-c:v", "libx264",
			"-preset", "ultrafast", "-tune", "zerolatency", "-threads", "1",
			"-x264-params", "repeat-headers=1",
		)
	}
	return append(args,
		"-profile:v", "baseline",
		"-g", strconv.Itoa(fps), "-bf", "0",
		"-b:v", bitrate, "-maxrate", bitrate, "-bufsize", bufsize,
		"-bsf:v", "dump_extra=freq=keyframe",
		"-f", "h264", "pipe:1",
	)
}

func rtcDarwinClampInt(v, low, high int) int {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}

// rtcDarwinBoundedBuffer keeps at most limit bytes and always accepts writes so a chatty process can never grow
// memory or block its stderr/stdout pipe.
type rtcDarwinBoundedBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       []byte
	truncated bool
}

func newRTCDarwinBoundedBuffer(limit int) *rtcDarwinBoundedBuffer {
	if limit <= 0 {
		limit = 1
	}
	return &rtcDarwinBoundedBuffer{limit: limit}
}

func (b *rtcDarwinBoundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
			b.truncated = true
		} else {
			b.buf = append(b.buf, p...)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *rtcDarwinBoundedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf...)
}

func (b *rtcDarwinBoundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func (b *rtcDarwinBoundedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// rtcDarwinFFmpegEncoder is one running FFmpeg encoder process with its pump and reaper goroutines.
type rtcDarwinFFmpegEncoder struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stderr    *rtcDarwinBoundedBuffer
	cfg       rtcVideoConfig
	samples   chan rtcVideoSample
	closed    chan struct{}
	done      chan struct{}
	closing   atomic.Bool
	closeOnce sync.Once
	writeMu   sync.Mutex
	errMu     sync.Mutex
	err       error
}

// startRTCDarwinFFmpeg starts one FFmpeg encoder process for path, kind and cfg. The process runs argv-only in its
// own process group; a spawn or pipe failure cleans up before returning.
func startRTCDarwinFFmpeg(ctx context.Context, path string, kind string, cfg rtcVideoConfig) (rtcVideoEncoder, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cfg = cfg.normalized()
	args := rtcDarwinFFmpegArgs(kind, cfg)
	cmd := rtcDarwinFFmpegCommand(path, args)
	if cmd == nil {
		return nil, errors.New("preview H.264 encoder command is unavailable")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("preview H.264 encoder stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("preview H.264 encoder stdout: %w", err)
	}
	stderr := newRTCDarwinBoundedBuffer(rtcDarwinStderrMaxBytes)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("preview H.264 encoder start: %w", err)
	}
	e := &rtcDarwinFFmpegEncoder{
		cmd:     cmd,
		stdin:   stdin,
		stdout:  stdout,
		stderr:  stderr,
		cfg:     cfg,
		samples: make(chan rtcVideoSample, rtcVideoSampleBuffer),
		closed:  make(chan struct{}),
		done:    make(chan struct{}),
	}
	go e.reap()
	return e, nil
}

func (e *rtcDarwinFFmpegEncoder) Samples() <-chan rtcVideoSample { return e.samples }

func (e *rtcDarwinFFmpegEncoder) Err() error {
	e.errMu.Lock()
	defer e.errMu.Unlock()
	return e.err
}

// WriteFrame writes one complete JPEG frame to the encoder's stdin pipe. It serializes concurrent writers and is
// unblocked by Close closing the pipe.
func (e *rtcDarwinFFmpegEncoder) WriteFrame(frame screenport.PreviewVideoFrame) error {
	if e.closing.Load() {
		return errRTCVideoEncoderStopped
	}
	if len(frame.JPEG) == 0 {
		return errRTCVideoEncoderRejected
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	if e.closing.Load() {
		return errRTCVideoEncoderStopped
	}
	if _, err := e.stdin.Write(frame.JPEG); err != nil {
		if e.closing.Load() {
			return errRTCVideoEncoderStopped
		}
		return fmt.Errorf("preview H.264 encoder input: %w", err)
	}
	return nil
}

// Close stops the encoder process group, reaps it and waits for the output pump to finish. Idempotent.
func (e *rtcDarwinFFmpegEncoder) Close() error {
	e.closeOnce.Do(func() {
		e.closing.Store(true)
		close(e.closed)
		_ = e.stdin.Close()
		e.signalGroup(syscall.SIGTERM)
		select {
		case <-e.done:
		case <-time.After(rtcDarwinCloseGrace):
			e.signalGroup(syscall.SIGKILL)
			<-e.done
		}
	})
	return nil
}

func (e *rtcDarwinFFmpegEncoder) signalGroup(sig syscall.Signal) {
	if e.cmd == nil || e.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-e.cmd.Process.Pid, sig)
}

func (e *rtcDarwinFFmpegEncoder) reap() {
	parseErr := e.pumpSamples()
	if parseErr != nil {
		e.signalGroup(syscall.SIGKILL)
	}
	waitErr := e.cmd.Wait()
	e.errMu.Lock()
	if !e.closing.Load() {
		switch {
		case parseErr != nil:
			e.err = parseErr
		case waitErr != nil:
			e.err = fmt.Errorf("preview H.264 encoder exited: %w%s", waitErr, e.stderrDetail())
		default:
			e.err = errRTCVideoEncoderStopped
		}
	}
	e.errMu.Unlock()
	close(e.samples)
	close(e.done)
}

func (e *rtcDarwinFFmpegEncoder) stderrDetail() string {
	s := strings.TrimSpace(e.stderr.String())
	if s == "" {
		return ""
	}
	if len(s) > 512 {
		s = s[:512]
	}
	return ": " + s
}

func (e *rtcDarwinFFmpegEncoder) pumpSamples() error {
	parser := newRTCDarwinH264Parser(e.cfg.MaxSampleBytes)
	buf := make([]byte, 32<<10)
	duration := time.Second / time.Duration(rtcDarwinClampInt(e.cfg.FPS, 1, 60))
	for {
		n, err := e.stdout.Read(buf)
		if n > 0 {
			units, perr := parser.Feed(buf[:n])
			if perr != nil {
				return perr
			}
			for _, unit := range units {
				if !e.deliverSample(rtcVideoSample{Data: unit, Duration: duration}) {
					return nil
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				units, perr := parser.Flush()
				if perr != nil {
					return perr
				}
				for _, unit := range units {
					if !e.deliverSample(rtcVideoSample{Data: unit, Duration: duration}) {
						return nil
					}
				}
				return nil
			}
			if e.closing.Load() {
				return nil
			}
			return fmt.Errorf("preview H.264 encoder output: %w", err)
		}
	}
}

func (e *rtcDarwinFFmpegEncoder) deliverSample(sample rtcVideoSample) bool {
	select {
	case <-e.closed:
		return false
	default:
	}
	select {
	case e.samples <- sample:
		return true
	case <-e.closed:
		return false
	}
}

// rtcDarwinH264Parser incrementally splits an Annex B H.264 byte stream into access units, bounded by maxSample.
// Start codes may split across Feed calls, additional slices of one picture stay in the same access unit, and a new
// access unit starts at an access unit delimiter, a picture-starting slice or parameter sets after a slice.
type rtcDarwinH264Parser struct {
	maxSample int
	nal       []byte
	zeros     int
	started   bool
	au        []byte
	hasAU     bool
	auHasVCL  bool
}

func newRTCDarwinH264Parser(maxSample int) *rtcDarwinH264Parser {
	if maxSample <= 0 {
		maxSample = rtcVideoMaxSampleBytes
	}
	return &rtcDarwinH264Parser{maxSample: maxSample}
}

// Feed consumes bytes and returns every complete access unit they finish.
func (p *rtcDarwinH264Parser) Feed(data []byte) ([][]byte, error) {
	var out [][]byte
	for _, b := range data {
		if b == 0 {
			p.zeros++
			continue
		}
		if b == 1 && p.zeros >= 2 {
			if p.started && len(p.nal) > 0 {
				if err := p.emitNAL(p.nal, &out); err != nil {
					return nil, err
				}
			}
			p.nal = p.nal[:0]
			p.started = true
			p.zeros = 0
			continue
		}
		if !p.started {
			p.zeros = 0
			continue
		}
		if len(p.nal)+p.zeros+1 > p.maxSample {
			return nil, errRTCVideoSampleTooLarge
		}
		for i := 0; i < p.zeros; i++ {
			p.nal = append(p.nal, 0)
		}
		p.zeros = 0
		p.nal = append(p.nal, b)
	}
	return out, nil
}

// Flush finishes the final NAL and every remaining access unit at end of stream.
func (p *rtcDarwinH264Parser) Flush() ([][]byte, error) {
	var out [][]byte
	if p.started && len(p.nal) > 0 {
		if err := p.emitNAL(p.nal, &out); err != nil {
			return nil, err
		}
	}
	p.nal = p.nal[:0]
	p.started = false
	p.zeros = 0
	if p.hasAU {
		out = append(out, p.takeAU())
	}
	return out, nil
}

func (p *rtcDarwinH264Parser) emitNAL(nal []byte, out *[][]byte) error {
	nalType := nal[0] & 0x1f
	if p.hasAU {
		boundary := false
		switch nalType {
		case 9:
			boundary = true
		case 1, 5:
			if p.auHasVCL {
				isZero, ok := rtcDarwinH264FirstMBIsZero(nal)
				boundary = !ok || isZero
			}
		case 6, 7, 8:
			boundary = p.auHasVCL
		}
		if boundary {
			*out = append(*out, p.takeAU())
		}
	}
	if len(p.au)+4+len(nal) > p.maxSample {
		return errRTCVideoSampleTooLarge
	}
	p.au = append(p.au, 0, 0, 0, 1)
	p.au = append(p.au, nal...)
	p.hasAU = true
	if nalType == 1 || nalType == 5 {
		p.auHasVCL = true
	}
	return nil
}

func (p *rtcDarwinH264Parser) takeAU() []byte {
	au := p.au
	p.au = nil
	p.hasAU = false
	p.auHasVCL = false
	return au
}

// rtcDarwinH264FirstMBIsZero reports whether a slice NAL starts a new picture: first_mb_in_slice == 0 in Exp-Golomb
// is a single leading 1 bit, which is the high bit of the first RBSP byte after the NAL header.
func rtcDarwinH264FirstMBIsZero(nal []byte) (isZero, ok bool) {
	if len(nal) < 2 {
		return false, false
	}
	return nal[1]&0x80 != 0, true
}

// rtcDarwinProbeVideoConfig is the small bounded configuration used by the encoder self-test.
func rtcDarwinProbeVideoConfig() rtcVideoConfig {
	return rtcVideoConfig{
		MaxWidth:       256,
		MaxHeight:      144,
		FPS:            30,
		BitrateKbps:    500,
		QueueFrames:    1,
		MaxFrameBytes:  rtcVideoMaxFrameBytes,
		MaxSampleBytes: 512 << 10,
	}
}

// rtcDarwinProbeJPEGFrames renders three small JPEG frames that the self-test feeds to an encoder through stdin.
func rtcDarwinProbeJPEGFrames() ([][]byte, error) {
	const width, height, frames = 256, 144, 3
	out := make([][]byte, 0, frames)
	for i := 0; i < frames; i++ {
		var frame bytes.Buffer
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		shade := uint8(96 + i*32)
		img.Pix = bytes.Repeat([]byte{shade, shade, shade, 255}, width*height)
		if err := jpeg.Encode(&frame, img, &jpeg.Options{Quality: 75}); err != nil {
			return nil, err
		}
		out = append(out, frame.Bytes())
	}
	return out, nil
}

// rtcDarwinProbeJPEGStream concatenates the three self-test JPEG frames into one image2pipe stream.
func rtcDarwinProbeJPEGStream() ([]byte, error) {
	frames, err := rtcDarwinProbeJPEGFrames()
	if err != nil {
		return nil, err
	}
	var stream bytes.Buffer
	for _, frame := range frames {
		stream.Write(frame)
	}
	return stream.Bytes(), nil
}

// defaultRTCDarwinSelfTest runs the same argv the runtime encoder uses against three JPEG frames and checks the
// Annex B output carries SPS, PPS and an IDR picture.
func defaultRTCDarwinSelfTest(ctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
	frames, err := rtcDarwinProbeJPEGStream()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, rtcDarwinFFmpegArgs(kind, cfg)...)
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = rtcDarwinWaitDelay
	cmd.Stdin = bytes.NewReader(frames)
	out := newRTCDarwinBoundedBuffer(rtcDarwinProbeOutMaxBytes)
	stderr := newRTCDarwinBoundedBuffer(rtcDarwinStderrMaxBytes)
	cmd.Stdout = out
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("self-test: %w%s", err, rtcDarwinProbeStderr(stderr))
	}
	if out.Truncated() {
		return errors.New("self-test: output is too large")
	}
	if err := rtcDarwinValidateH264ProbeOutput(out.Bytes()); err != nil {
		return fmt.Errorf("self-test: %w", err)
	}
	return nil
}

func rtcDarwinProbeStderr(buf *rtcDarwinBoundedBuffer) string {
	s := strings.TrimSpace(buf.String())
	if s == "" {
		return ""
	}
	if len(s) > 256 {
		s = s[:256]
	}
	return " (" + s + ")"
}

// defaultRTCDarwinListEncoders asks ffmpeg for its encoder list with a bounded output buffer and timeout context.
func defaultRTCDarwinListEncoders(ctx context.Context, path string) (string, error) {
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-encoders")
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = rtcDarwinWaitDelay
	out := newRTCDarwinBoundedBuffer(rtcDarwinProbeListMaxBytes)
	cmd.Stdout = out
	cmd.Stderr = newRTCDarwinBoundedBuffer(rtcDarwinStderrMaxBytes)
	if err := cmd.Run(); err != nil {
		return "", err
	}
	if out.Truncated() {
		return "", errors.New("encoder list is too large")
	}
	return out.String(), nil
}

// rtcDarwinValidateH264ProbeOutput checks that probed bytes are Annex B H.264 with SPS, PPS and an IDR slice.
func rtcDarwinValidateH264ProbeOutput(data []byte) error {
	parser := newRTCDarwinH264Parser(rtcDarwinProbeOutMaxBytes)
	units, err := parser.Feed(data)
	if err != nil {
		return err
	}
	final, err := parser.Flush()
	if err != nil {
		return err
	}
	units = append(units, final...)
	if len(units) == 0 {
		return errors.New("no H.264 access unit produced")
	}
	var sps, pps, idr bool
	for _, unit := range units {
		for _, nal := range rtcDarwinSplitAnnexBNALs(unit) {
			switch nal[0] & 0x1f {
			case 7:
				sps = true
			case 8:
				pps = true
			case 5:
				idr = true
			}
		}
	}
	if !sps || !pps || !idr {
		return fmt.Errorf("H.264 output lacks parameter sets or an IDR picture (sps=%t pps=%t idr=%t)", sps, pps, idr)
	}
	return nil
}

func rtcDarwinSplitAnnexBNALs(data []byte) [][]byte {
	var nals [][]byte
	start := -1
	i := 0
	for i+2 < len(data) {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			if start >= 0 && i > start {
				nals = append(nals, data[start:i])
			}
			i += 3
			start = i
			continue
		}
		i++
	}
	if start >= 0 && start < len(data) {
		nal := data[start:]
		for len(nal) > 0 && nal[len(nal)-1] == 0 {
			nal = nal[:len(nal)-1]
		}
		if len(nal) > 0 {
			nals = append(nals, nal)
		}
	}
	return nals
}
