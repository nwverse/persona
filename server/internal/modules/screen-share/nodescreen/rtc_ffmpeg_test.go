//go:build linux

package nodescreen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

// TestRTCFFmpegEncoderHelperProcess is the child process the FFmpeg lifecycle tests run through rtcFFmpegCommand. It
// speaks the encoder protocol (JPEG frames on stdin, Annex B H.264 access units on stdout) without a shell.
func TestRTCFFmpegEncoderHelperProcess(t *testing.T) {
	mode := os.Getenv("PERSONA_TEST_RTC_FFMPEG_HELPER")
	if mode == "" {
		return
	}
	unit := []byte{0, 0, 0, 1, 0x65, 0x80, 0x01}
	switch mode {
	case "echo":
		pending := make([]byte, 0, 16)
		buf := make([]byte, 16)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				pending = append(pending, buf[:n]...)
				for len(pending) >= 4 {
					pending = pending[4:]
					if _, werr := os.Stdout.Write(unit); werr != nil {
						os.Exit(0)
					}
				}
			}
			if err != nil {
				os.Exit(0)
			}
		}
	case "fail":
		buf := make([]byte, 4)
		_, _ = io.ReadFull(os.Stdin, buf)
		_, _ = os.Stdout.Write(unit)
		os.Exit(3)
	case "hang":
		pidFile := os.Getenv("PERSONA_TEST_RTC_FFMPEG_PIDFILE")
		child := exec.Command(os.Args[0], "-test.run=^TestRTCFFmpegEncoderHelperProcess$", "--")
		child.Env = []string{"PERSONA_TEST_RTC_FFMPEG_HELPER=sleep"}
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		if pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid)+"\n"), 0o600)
		}
		select {}
	case "sleep":
		select {}
	}
}

func rtcTestFFmpegCommand(t *testing.T, mode string, extraEnv ...string) func(string, []string) *exec.Cmd {
	t.Helper()
	return func(string, []string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRTCFFmpegEncoderHelperProcess$", "--")
		cmd.Env = append([]string{"PERSONA_TEST_RTC_FFMPEG_HELPER=" + mode}, extraEnv...)
		return cmd
	}
}

func withRTCTestFFmpegCommand(t *testing.T, command func(string, []string) *exec.Cmd) {
	t.Helper()
	old := rtcFFmpegCommand
	t.Cleanup(func() { rtcFFmpegCommand = old })
	rtcFFmpegCommand = command
}

func rtcTestArgsContain(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j := range seq {
			if args[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func TestRTCFFmpegArgsBoundedAndArgvOnly(t *testing.T) {
	huge := rtcVideoConfig{MaxWidth: 9999, MaxHeight: 9999, FPS: 999, BitrateKbps: 99999}
	for _, kind := range []string{rtcVideoEncoderVAAPI, rtcVideoEncoderNVENC, rtcVideoEncoderLibX264} {
		t.Run(string(kind), func(t *testing.T) {
			args := buildRTCFFmpegArgs(kind, huge)
			for _, arg := range args {
				switch arg {
				case "sh", "bash", "-c":
					t.Fatalf("%s args use a shell: %v", kind, args)
				}
			}
			for _, want := range [][]string{
				{"-f", "image2pipe", "-vcodec", "mjpeg", "-framerate", "60", "-i", "pipe:0"},
				{"-b:v", "8000k", "-maxrate", "8000k", "-bufsize", "16000k"},
				{"-g", "60", "-bf", "0"},
				{"-f", "h264", "pipe:1"},
				{"-profile:v", "baseline"},
			} {
				if !rtcTestArgsContain(args, want...) {
					t.Fatalf("%s args %v lack %v", kind, args, want)
				}
			}
			scale := "scale='min(3840,iw)':'min(2400,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2"
			switch kind {
			case rtcVideoEncoderVAAPI:
				if !rtcTestArgsContain(args, "-vaapi_device", "/dev/dri/renderD128") ||
					!rtcTestArgsContain(args, "-c:v", "h264_vaapi") ||
					!rtcTestArgsContain(args, "-vf", scale+",format=nv12,hwupload") {
					t.Fatalf("vaapi args = %v", args)
				}
				if indexOfArg(args, "-vaapi_device") > indexOfArg(args, "-i") {
					t.Fatalf("vaapi device must precede the input: %v", args)
				}
			case rtcVideoEncoderNVENC:
				if !rtcTestArgsContain(args, "-c:v", "h264_nvenc", "-tune", "ll") ||
					!rtcTestArgsContain(args, "-vf", scale+",format=nv12") {
					t.Fatalf("nvenc args = %v", args)
				}
			case rtcVideoEncoderLibX264:
				if !rtcTestArgsContain(args, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-threads", "1") ||
					!rtcTestArgsContain(args, "-vf", scale) {
					t.Fatalf("libx264 args = %v", args)
				}
			}
		})
	}
}

func TestRTCFFmpegArgsEvenDimensionsForOddViewports(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  rtcVideoConfig
		want string
	}{
		{
			name: "odd width viewport bound",
			cfg:  rtcVideoConfig{MaxWidth: 601, MaxHeight: 400},
			want: "scale='min(601,iw)':'min(400,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2",
		},
		{
			name: "odd height viewport bound",
			cfg:  rtcVideoConfig{MaxWidth: 400, MaxHeight: 601},
			want: "scale='min(400,iw)':'min(601,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2",
		},
		{
			name: "odd width and height viewport bound",
			cfg:  rtcVideoConfig{MaxWidth: 601, MaxHeight: 401},
			want: "scale='min(601,iw)':'min(401,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{rtcVideoEncoderVAAPI, rtcVideoEncoderNVENC, rtcVideoEncoderLibX264} {
				args := buildRTCFFmpegArgs(kind, tc.cfg)
				switch kind {
				case rtcVideoEncoderVAAPI:
					if !rtcTestArgsContain(args, "-vf", tc.want+",format=nv12,hwupload") {
						t.Fatalf("vaapi args = %v, want even-constrained scale %q before format=nv12", args, tc.want)
					}
				case rtcVideoEncoderNVENC:
					if !rtcTestArgsContain(args, "-vf", tc.want+",format=nv12") {
						t.Fatalf("nvenc args = %v, want even-constrained scale %q before format=nv12", args, tc.want)
					}
				case rtcVideoEncoderLibX264:
					if !rtcTestArgsContain(args, "-vf", tc.want) {
						t.Fatalf("libx264 args = %v, want even-constrained scale %q", args, tc.want)
					}
				}
			}
		})
	}
}

func indexOfArg(args []string, want string) int {
	for i, arg := range args {
		if arg == want {
			return i
		}
	}
	return -1
}

func appendTestNAL(buf *bytes.Buffer, startCode []byte, nal []byte) {
	buf.Write(startCode)
	buf.Write(nal)
}

func TestRTCH264ParserGroupsAccessUnits(t *testing.T) {
	var stream bytes.Buffer
	sps := []byte{0x67, 0x42, 0xe0, 0x1f}
	pps := []byte{0x68, 0xce}
	idr := []byte{0x65, 0x88, 0x84}
	pFrame := []byte{0x41, 0x80, 0x01}
	sliceA := []byte{0x41, 0x80, 0x02}
	sliceB := []byte{0x41, 0x10, 0x03}
	aud := []byte{0x09, 0xf0}
	idr2 := []byte{0x65, 0x88, 0x85}
	four := []byte{0, 0, 0, 1}
	three := []byte{0, 0, 1}
	appendTestNAL(&stream, four, sps)
	appendTestNAL(&stream, three, pps)
	appendTestNAL(&stream, four, idr)
	appendTestNAL(&stream, four, pFrame)
	appendTestNAL(&stream, three, sliceA)
	appendTestNAL(&stream, four, sliceB)
	appendTestNAL(&stream, four, aud)
	appendTestNAL(&stream, four, idr2)
	data := stream.Bytes()

	parser := newRTCH264Parser(1024)
	var units [][]byte
	// Feed one byte at a time so start codes and NAL bodies split across every boundary.
	for i := 0; i < len(data); i++ {
		got, err := parser.Feed(data[i : i+1])
		if err != nil {
			t.Fatalf("feed byte %d: %v", i, err)
		}
		units = append(units, got...)
	}
	tail, err := parser.Flush()
	if err != nil {
		t.Fatal(err)
	}
	units = append(units, tail...)
	if len(units) != 4 {
		t.Fatalf("access units = %d, want 4 (sps/pps/idr, p, two slices, aud/idr)", len(units))
	}
	types := func(unit []byte) []byte {
		var out []byte
		for _, nal := range rtcSplitAnnexBNALs(unit) {
			out = append(out, nal[0]&0x1f)
		}
		return out
	}
	wantTypes := [][]byte{{7, 8, 5}, {1}, {1, 1}, {9, 5}}
	for i, want := range wantTypes {
		if got := types(units[i]); !bytes.Equal(got, want) {
			t.Fatalf("unit %d NAL types = %v, want %v", i, got, want)
		}
	}
	// Multi-slice framing keeps the second slice in the same access unit.
	if !bytes.Contains(units[2], sliceA) || !bytes.Contains(units[2], sliceB) {
		t.Fatalf("multi-slice unit = %x, want both slices", units[2])
	}

	// A single NAL larger than the bound fails closed.
	tiny := newRTCH264Parser(8)
	oversized := append(append([]byte{}, four...), 0x65)
	oversized = append(oversized, bytes.Repeat([]byte{0xaa}, 16)...)
	if _, err := tiny.Feed(oversized); !errors.Is(err, errRTCVideoSampleTooLarge) {
		t.Fatalf("oversized NAL error = %v, want sample-too-large", err)
	}
}

func TestRTCH264FirstMBIsZero(t *testing.T) {
	if _, ok := rtcH264FirstMBIsZero([]byte{0x65}); ok {
		t.Fatal("header-only NAL reported a parsed slice")
	}
	if zero, ok := rtcH264FirstMBIsZero([]byte{0x65, 0x80}); !ok || !zero {
		t.Fatalf("leading-one first_mb = %t/%t, want zero/true", zero, ok)
	}
	if zero, ok := rtcH264FirstMBIsZero([]byte{0x41, 0x10}); !ok || zero {
		t.Fatalf("second-slice first_mb = %t/%t, want nonzero/true", zero, ok)
	}
}

func TestRTCValidateH264ProbeOutput(t *testing.T) {
	var valid bytes.Buffer
	appendTestNAL(&valid, []byte{0, 0, 0, 1}, []byte{0x67, 0x42, 0xe0, 0x1f})
	appendTestNAL(&valid, []byte{0, 0, 0, 1}, []byte{0x68, 0xce})
	appendTestNAL(&valid, []byte{0, 0, 0, 1}, []byte{0x65, 0x88, 0x84})
	if err := rtcValidateH264ProbeOutput(valid.Bytes()); err != nil {
		t.Fatalf("valid output rejected: %v", err)
	}
	var noPPS bytes.Buffer
	appendTestNAL(&noPPS, []byte{0, 0, 0, 1}, []byte{0x67, 0x42, 0xe0, 0x1f})
	appendTestNAL(&noPPS, []byte{0, 0, 0, 1}, []byte{0x65, 0x88, 0x84})
	if err := rtcValidateH264ProbeOutput(noPPS.Bytes()); err == nil {
		t.Fatal("output without PPS accepted")
	}
	if err := rtcValidateH264ProbeOutput(nil); err == nil {
		t.Fatal("empty output accepted")
	}
}

func TestRTCFFmpegEncoderForwardsSamplesAndReapsOnClose(t *testing.T) {
	withRTCTestFFmpegCommand(t, rtcTestFFmpegCommand(t, "echo"))
	enc, err := startRTCLinuxFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderLibX264, rtcProbeVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*ffmpegEncoder)
	pid := raw.cmd.Process.Pid
	frame := screenport.PreviewVideoFrame{JPEG: []byte{0xff, 0xd8, 0xff, 0xd9}, Width: 4, Height: 4}
	for i := 0; i < 4; i++ {
		if err := enc.WriteFrame(frame); err != nil {
			t.Fatalf("WriteFrame %d: %v", i, err)
		}
	}
	want := []byte{0, 0, 0, 1, 0x65, 0x80, 0x01}
	// The parser holds the last NAL until the next access unit, so the fourth frame completes the second sample.
	for i := 0; i < 2; i++ {
		select {
		case sample, ok := <-enc.Samples():
			if !ok {
				t.Fatalf("samples closed before sample %d: %v", i, enc.Err())
			}
			if !bytes.Equal(sample.Data, want) || sample.Duration != time.Second/30 {
				t.Fatalf("sample %d = %x/%v, want %x/%v", i, sample.Data, sample.Duration, want, time.Second/30)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for sample %d", i)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if err := enc.Err(); err != nil {
		t.Fatalf("Err after clean Close = %v", err)
	}
	if err := enc.WriteFrame(frame); err == nil {
		t.Fatal("WriteFrame after Close succeeded")
	}
	drainDeadline := time.After(time.Second)
drained:
	for {
		select {
		case _, ok := <-enc.Samples():
			if !ok {
				break drained
			}
		case <-drainDeadline:
			t.Fatal("sample stream did not close")
		}
	}
	waitWithin(t, 2*time.Second, "encoder process reaped after Close", func() bool {
		_, statErr := os.Stat(fmt.Sprintf("/proc/%d", pid))
		return os.IsNotExist(statErr)
	})
}

func TestRTCFFmpegEncoderUnexpectedExitReportsError(t *testing.T) {
	withRTCTestFFmpegCommand(t, rtcTestFFmpegCommand(t, "fail"))
	enc, err := startRTCLinuxFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderLibX264, rtcProbeVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*ffmpegEncoder)
	pid := raw.cmd.Process.Pid
	if err := enc.WriteFrame(screenport.PreviewVideoFrame{JPEG: []byte{0xff, 0xd8, 0xff, 0xd9}, Width: 4, Height: 4}); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	deadline := time.After(3 * time.Second)
	closed := false
	for !closed {
		select {
		case _, ok := <-enc.Samples():
			if !ok {
				closed = true
			}
		case <-deadline:
			t.Fatal("encoder exit did not close the sample stream")
		}
	}
	if err := enc.Err(); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("Err = %v, want an unexpected-exit error", err)
	}
	t.Cleanup(func() { _ = enc.Close() })
	if _, statErr := os.Stat(fmt.Sprintf("/proc/%d", pid)); !os.IsNotExist(statErr) {
		t.Fatalf("exited encoder process %d was not reaped: %v", pid, statErr)
	}
}

func TestRTCFFmpegEncoderCloseKillsProcessGroupWithoutZombie(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	withRTCTestFFmpegCommand(t, rtcTestFFmpegCommand(t, "hang", "PERSONA_TEST_RTC_FFMPEG_PIDFILE="+pidFile))
	enc, err := startRTCLinuxFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderLibX264, rtcProbeVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*ffmpegEncoder)
	parentPID := raw.cmd.Process.Pid
	var grandchildPID int
	eventually(t, "helper wrote the grandchild pid", func() bool {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 0 {
			return false
		}
		grandchildPID = pid
		return true
	})
	if err := syscall.Kill(parentPID, 0); err != nil {
		t.Fatalf("parent %d not alive before Close: %v", parentPID, err)
	}
	if err := syscall.Kill(grandchildPID, 0); err != nil {
		t.Fatalf("grandchild %d not alive before Close: %v", grandchildPID, err)
	}
	start := time.Now()
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Close took %s, want bounded teardown", elapsed)
	}
	waitWithin(t, 2*time.Second, "parent process reaped", func() bool {
		_, statErr := os.Stat(fmt.Sprintf("/proc/%d", parentPID))
		return os.IsNotExist(statErr)
	})
	waitWithin(t, 2*time.Second, "grandchild process group killed", func() bool {
		err := syscall.Kill(grandchildPID, 0)
		return errors.Is(err, syscall.ESRCH)
	})
}

func TestRTCFFmpegEncoderConcurrentWriteClose(t *testing.T) {
	withRTCTestFFmpegCommand(t, rtcTestFFmpegCommand(t, "echo"))
	for i := 0; i < 5; i++ {
		enc, err := startRTCLinuxFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderLibX264, rtcProbeVideoConfig())
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			frame := screenport.PreviewVideoFrame{JPEG: []byte{0xff, 0xd8, 0xff, 0xd9}, Width: 4, Height: 4}
			for j := 0; j < 100; j++ {
				if err := enc.WriteFrame(frame); err != nil {
					return
				}
			}
		}()
		time.Sleep(time.Millisecond) // sleep-ok: lets the writer block on the helper pipe before Close overlaps it
		done := make(chan error, 1)
		go func() { done <- enc.Close() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("iteration %d Close = %v", i, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("iteration %d Close deadlocked", i)
		}
		wgDone := make(chan struct{})
		go func() {
			wg.Wait()
			close(wgDone)
		}()
		select {
		case <-wgDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("iteration %d writer blocked after Close", i)
		}
	}
}

func TestStartRTCLinuxFFmpegHonorsCanceledContext(t *testing.T) {
	old := rtcFFmpegCommand
	t.Cleanup(func() { rtcFFmpegCommand = old })
	called := false
	rtcFFmpegCommand = func(string, []string) *exec.Cmd {
		called = true
		return exec.Command("/nonexistent/ffmpeg")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := startRTCLinuxFFmpeg(ctx, "/usr/bin/ffmpeg", rtcVideoEncoderLibX264, rtcProbeVideoConfig()); !errors.Is(err, context.Canceled) {
		t.Fatalf("start with canceled context = %v, want canceled", err)
	}
	if called {
		t.Fatal("canceled start spawned the encoder command")
	}
}
