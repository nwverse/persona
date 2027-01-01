//go:build linux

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

// FFmpeg-backed H.264 encoder for the Linux preview video track. The executable path comes from the fixed-path
// probe in rtc_linux.go; every process is spawned argv-only (never through a shell), in its own process group, with
// bounded stdout, stderr, frame, access-unit and bitrate limits, and is always signalled and reaped on teardown.

const (
	rtcFFmpegProbeListMaxBytes = 128 << 10
	rtcFFmpegProbeOutMaxBytes  = 1 << 20
	rtcFFmpegStderrMaxBytes    = 4 << 10
	rtcFFmpegWaitDelay         = 500 * time.Millisecond
	rtcFFmpegCloseGrace        = 150 * time.Millisecond
)

// rtcFFmpegCommand builds the encoder process command. Production runs the fixed executable path with argv only
// and an empty environment; a test may replace it to run an in-process helper with the same lifecycle.
var rtcFFmpegCommand = func(path string, args []string) *exec.Cmd {
	cmd := exec.Command(path, args...)
	cmd.Env = []string{}
	return cmd
}

// rtcFFmpegArgs builds the argv passed to ffmpeg for kind. The dimensions, frame rate and bitrate are clamped so
// the encoder's memory, queue and network use stay bounded. A variable for tests.
var rtcFFmpegArgs = buildRTCFFmpegArgs

func buildRTCFFmpegArgs(kind string, cfg rtcVideoConfig) []string {
	cfg = cfg.normalized()
	width := rtcClampInt(cfg.MaxWidth, 64, 3840)
	height := rtcClampInt(cfg.MaxHeight, 64, 2400)
	fps := rtcClampInt(cfg.FPS, 1, 60)
	kbps := rtcClampInt(cfg.BitrateKbps, 100, 8000)
	bitrate := fmt.Sprintf("%dk", kbps)
	bufsize := fmt.Sprintf("%dk", kbps*2)
	// H.264 yuv420p and NV12 encoders require even dimensions, so an odd viewport such as 601x400 at DPR 1
	// fails libx264, VAAPI and NVENC initialization unless the scaled output stays divisible by two.
	scale := fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2", width, height)
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if kind == rtcVideoEncoderVAAPI {
		args = append(args, "-vaapi_device", rtcLinuxVAAPIDevice)
	}
	args = append(args,
		"-filter_threads", "1",
		"-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-framerate", strconv.Itoa(fps), "-i", "pipe:0",
		"-an", "-sn", "-dn",
	)
	switch kind {
	case rtcVideoEncoderVAAPI:
		args = append(args, "-vf", scale+",format=nv12,hwupload", "-c:v", "h264_vaapi")
	case rtcVideoEncoderNVENC:
		args = append(args, "-vf", scale+",format=nv12", "-c:v", "h264_nvenc", "-tune", "ll")
	default:
		args = append(args, "-vf", scale, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-threads", "1")
	}
	return append(args,
		"-profile:v", "baseline",
		"-g", strconv.Itoa(fps), "-bf", "0",
		"-b:v", bitrate, "-maxrate", bitrate, "-bufsize", bufsize,
		"-f", "h264", "pipe:1",
	)
}

func rtcClampInt(v, low, high int) int {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}

// rtcBoundedBuffer keeps at most limit bytes and always accepts writes so a chatty process can never grow memory or
// block its stderr/stdout pipe.
type rtcBoundedBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       []byte
	truncated bool
}

func newRTCBoundedBuffer(limit int) *rtcBoundedBuffer {
	if limit <= 0 {
		limit = 1
	}
	return &rtcBoundedBuffer{limit: limit}
}

func (b *rtcBoundedBuffer) Write(p []byte) (int, error) {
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

func (b *rtcBoundedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf...)
}

func (b *rtcBoundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func (b *rtcBoundedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// ffmpegEncoder is one running FFmpeg encoder process with its pump and reaper goroutines.
type ffmpegEncoder struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stderr    *rtcBoundedBuffer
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

// startRTCLinuxFFmpeg starts one FFmpeg encoder process for path, kind and cfg. The process runs argv-only in its
// own process group; a spawn or pipe failure cleans up before returning.
func startRTCLinuxFFmpeg(ctx context.Context, path string, kind string, cfg rtcVideoConfig) (rtcVideoEncoder, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cfg = cfg.normalized()
	args := rtcFFmpegArgs(kind, cfg)
	cmd := rtcFFmpegCommand(path, args)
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
	stderr := newRTCBoundedBuffer(rtcFFmpegStderrMaxBytes)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("preview H.264 encoder start: %w", err)
	}
	e := &ffmpegEncoder{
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

func (e *ffmpegEncoder) Samples() <-chan rtcVideoSample { return e.samples }

func (e *ffmpegEncoder) Err() error {
	e.errMu.Lock()
	defer e.errMu.Unlock()
	return e.err
}

// WriteFrame writes one complete JPEG frame to the encoder's stdin pipe. It serializes concurrent writers and is
// unblocked by Close closing the pipe.
func (e *ffmpegEncoder) WriteFrame(frame screenport.PreviewVideoFrame) error {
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
func (e *ffmpegEncoder) Close() error {
	e.closeOnce.Do(func() {
		e.closing.Store(true)
		close(e.closed)
		_ = e.stdin.Close()
		e.signalGroup(syscall.SIGTERM)
		select {
		case <-e.done:
		case <-time.After(rtcFFmpegCloseGrace):
			e.signalGroup(syscall.SIGKILL)
			<-e.done
		}
	})
	return nil
}

func (e *ffmpegEncoder) signalGroup(sig syscall.Signal) {
	if e.cmd == nil || e.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-e.cmd.Process.Pid, sig)
}

func (e *ffmpegEncoder) reap() {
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

func (e *ffmpegEncoder) stderrDetail() string {
	s := strings.TrimSpace(e.stderr.String())
	if s == "" {
		return ""
	}
	if len(s) > 512 {
		s = s[:512]
	}
	return ": " + s
}

func (e *ffmpegEncoder) pumpSamples() error {
	parser := newRTCH264Parser(e.cfg.MaxSampleBytes)
	buf := make([]byte, 32<<10)
	duration := time.Second / time.Duration(rtcClampInt(e.cfg.FPS, 1, 60))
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

func (e *ffmpegEncoder) deliverSample(sample rtcVideoSample) bool {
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

// rtcH264Parser incrementally splits an Annex B H.264 byte stream into access units, bounded by maxSample. Start
// codes may split across Feed calls, additional slices of one picture stay in the same access unit, and a new
// access unit starts at an access unit delimiter, a picture-starting slice or parameter sets after a slice.
type rtcH264Parser struct {
	maxSample int
	nal       []byte
	zeros     int
	started   bool
	au        []byte
	hasAU     bool
	auHasVCL  bool
}

func newRTCH264Parser(maxSample int) *rtcH264Parser {
	if maxSample <= 0 {
		maxSample = rtcVideoMaxSampleBytes
	}
	return &rtcH264Parser{maxSample: maxSample}
}

// Feed consumes bytes and returns every complete access unit they finish.
func (p *rtcH264Parser) Feed(data []byte) ([][]byte, error) {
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
func (p *rtcH264Parser) Flush() ([][]byte, error) {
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

func (p *rtcH264Parser) emitNAL(nal []byte, out *[][]byte) error {
	nalType := nal[0] & 0x1f
	if p.hasAU {
		boundary := false
		switch nalType {
		case 9:
			boundary = true
		case 1, 5:
			if p.auHasVCL {
				isZero, ok := rtcH264FirstMBIsZero(nal)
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

func (p *rtcH264Parser) takeAU() []byte {
	au := p.au
	p.au = nil
	p.hasAU = false
	p.auHasVCL = false
	return au
}

// rtcH264FirstMBIsZero reports whether a slice NAL starts a new picture: first_mb_in_slice == 0 in Exp-Golomb is a
// single leading 1 bit, which is the high bit of the first RBSP byte after the NAL header.
func rtcH264FirstMBIsZero(nal []byte) (isZero, ok bool) {
	if len(nal) < 2 {
		return false, false
	}
	return nal[1]&0x80 != 0, true
}

// rtcProbeVideoConfig is the small bounded configuration used by the encoder self-test.
func rtcProbeVideoConfig() rtcVideoConfig {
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

// rtcProbeJPEGStream renders three small JPEG frames that the self-test feeds to an encoder through stdin.
func rtcProbeJPEGStream() ([]byte, error) {
	const width, height, frames = 256, 144, 3
	var stream bytes.Buffer
	for i := 0; i < frames; i++ {
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		shade := uint8(96 + i*32)
		img.Pix = bytes.Repeat([]byte{shade, shade, shade, 255}, width*height)
		if err := jpeg.Encode(&stream, img, &jpeg.Options{Quality: 75}); err != nil {
			return nil, err
		}
	}
	return stream.Bytes(), nil
}

// defaultRTCLinuxSelfTest runs the same argv the runtime encoder uses against three JPEG frames and checks the
// Annex B output carries SPS, PPS and an IDR picture.
func defaultRTCLinuxSelfTest(ctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
	frames, err := rtcProbeJPEGStream()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, rtcFFmpegArgs(kind, cfg)...)
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = rtcFFmpegWaitDelay
	cmd.Stdin = bytes.NewReader(frames)
	out := newRTCBoundedBuffer(rtcFFmpegProbeOutMaxBytes)
	stderr := newRTCBoundedBuffer(rtcFFmpegStderrMaxBytes)
	cmd.Stdout = out
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("self-test: %w%s", err, rtcProbeStderr(stderr))
	}
	if out.Truncated() {
		return errors.New("self-test: output is too large")
	}
	if err := rtcValidateH264ProbeOutput(out.Bytes()); err != nil {
		return fmt.Errorf("self-test: %w", err)
	}
	return nil
}

func rtcProbeStderr(buf *rtcBoundedBuffer) string {
	s := strings.TrimSpace(buf.String())
	if s == "" {
		return ""
	}
	if len(s) > 256 {
		s = s[:256]
	}
	return " (" + s + ")"
}

// defaultRTCLinuxListEncoders asks ffmpeg for its encoder list with a bounded output buffer and timeout context.
func defaultRTCLinuxListEncoders(ctx context.Context, path string) (string, error) {
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-encoders")
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = rtcFFmpegWaitDelay
	out := newRTCBoundedBuffer(rtcFFmpegProbeListMaxBytes)
	cmd.Stdout = out
	cmd.Stderr = newRTCBoundedBuffer(rtcFFmpegStderrMaxBytes)
	if err := cmd.Run(); err != nil {
		return "", err
	}
	if out.Truncated() {
		return "", errors.New("encoder list is too large")
	}
	return out.String(), nil
}

// rtcValidateH264ProbeOutput checks that probed bytes are Annex B H.264 with SPS, PPS and an IDR slice.
func rtcValidateH264ProbeOutput(data []byte) error {
	parser := newRTCH264Parser(rtcFFmpegProbeOutMaxBytes)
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
		for _, nal := range rtcSplitAnnexBNALs(unit) {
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

func rtcSplitAnnexBNALs(data []byte) [][]byte {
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
