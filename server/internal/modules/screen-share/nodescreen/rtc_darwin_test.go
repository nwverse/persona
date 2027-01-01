//go:build darwin

package nodescreen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func darwinEncoderList(names ...string) string {
	var b strings.Builder
	b.WriteString("Encoders:\n V..... = Video\n ------\n")
	for _, name := range names {
		b.WriteString(" V....D " + name + "             " + name + " H.264 / AVC\n")
	}
	return b.String()
}

type rtcDarwinProbeFixture struct {
	t         *testing.T
	path      string
	list      string
	listErr   error
	selfErrs  map[string]error
	selfBlock bool
	listCalls atomic.Int32
	selfMu    sync.Mutex
	selfCalls []string
	now       time.Time
}

func newRTCDarwinProbeFixture(t *testing.T, setup func(*rtcDarwinProbeFixture)) *rtcDarwinProbeFixture {
	t.Helper()
	f := &rtcDarwinProbeFixture{
		t:        t,
		list:     darwinEncoderList("h264_videotoolbox", "libx264"),
		selfErrs: map[string]error{},
		now:      time.Unix(1_800_000_000, 0),
	}
	f.path = filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(f.path, []byte("fake ffmpeg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if setup != nil {
		setup(f)
	}
	oldPaths := rtcDarwinFFmpegPaths
	oldWait := rtcDarwinProbeWait
	oldRetry := rtcDarwinProbeRetry
	oldNow := rtcDarwinProbeNow
	oldList := rtcDarwinListEncoders
	oldSelf := rtcDarwinEncoderSelfTest
	oldProbe := rtcDarwinProbe
	t.Cleanup(func() {
		rtcDarwinFFmpegPaths = oldPaths
		rtcDarwinProbeWait = oldWait
		rtcDarwinProbeRetry = oldRetry
		rtcDarwinProbeNow = oldNow
		rtcDarwinListEncoders = oldList
		rtcDarwinEncoderSelfTest = oldSelf
		rtcDarwinProbe = oldProbe
	})

	rtcDarwinFFmpegPaths = []string{filepath.Join(t.TempDir(), "missing"), f.path}
	rtcDarwinProbeWait = 5 * time.Second
	rtcDarwinProbeRetry = time.Minute
	rtcDarwinProbeNow = func() time.Time { return f.now }
	rtcDarwinListEncoders = func(ctx context.Context, path string) (string, error) {
		f.listCalls.Add(1)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return f.list, f.listErr
	}
	rtcDarwinEncoderSelfTest = func(ctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
		f.selfMu.Lock()
		f.selfCalls = append(f.selfCalls, kind)
		f.selfMu.Unlock()
		if f.selfBlock {
			<-ctx.Done()
			return ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if cfg.MaxWidth <= 0 || cfg.MaxHeight <= 0 {
			t.Errorf("probe config lost dimensions: %+v", cfg)
		}
		return f.selfErrs[kind]
	}
	rtcDarwinProbe = &rtcDarwinEncoderProbe{}
	return f
}

func (f *rtcDarwinProbeFixture) calls() []string {
	f.selfMu.Lock()
	defer f.selfMu.Unlock()
	return append([]string(nil), f.selfCalls...)
}

func TestRTCDarwinFFmpegPathsAreFixedAbsolutePaths(t *testing.T) {
	want := []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/opt/local/bin/ffmpeg", "/usr/bin/ffmpeg", "/bin/ffmpeg"}
	got := rtcDarwinFFmpegPaths
	if len(got) != len(want) {
		t.Fatalf("fixed ffmpeg paths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fixed ffmpeg path %d = %q, want %q", i, got[i], want[i])
		}
	}
	// The leading Homebrew and MacPorts paths match the documented screen x264 probe order.
	for i, path := range screenFFmpegPaths {
		if got[i] != path {
			t.Fatalf("fixed ffmpeg path %d = %q, want screen x264 path %q", i, got[i], path)
		}
	}
}

func TestRTCDarwinFFmpegPathsIncludeDocumentedMacPortsPath(t *testing.T) {
	for i, want := range screenFFmpegPaths {
		if i >= len(rtcDarwinFFmpegPaths) || rtcDarwinFFmpegPaths[i] != want {
			t.Fatalf("fixed ffmpeg path %d = %q, want %q from the documented screen x264 order", i, rtcDarwinFFmpegPaths[min(i, len(rtcDarwinFFmpegPaths)-1)], want)
		}
	}
	macPorts := rtcDarwinIndexOfString(rtcDarwinFFmpegPaths, "/opt/local/bin/ffmpeg")
	if macPorts < 0 {
		t.Fatalf("fixed ffmpeg paths %v lack the MacPorts path /opt/local/bin/ffmpeg", rtcDarwinFFmpegPaths)
	}
	if homebrew := rtcDarwinIndexOfString(rtcDarwinFFmpegPaths, "/opt/homebrew/bin/ffmpeg"); homebrew < 0 || homebrew >= macPorts {
		t.Fatalf("MacPorts path index %d must follow Homebrew in %v", macPorts, rtcDarwinFFmpegPaths)
	}
}

func rtcDarwinIndexOfString(values []string, want string) int {
	for i, v := range values {
		if v == want {
			return i
		}
	}
	return -1
}

func TestRTCDarwinProbeSelectsInFixedOrder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(*rtcDarwinProbeFixture)
		want      string
		wantCalls []string
	}{
		{
			name:      "videotoolbox first when all pass",
			setup:     func(f *rtcDarwinProbeFixture) {},
			want:      rtcVideoEncoderVideoToolbox,
			wantCalls: []string{rtcVideoEncoderVideoToolbox},
		},
		{
			name: "libx264 when videotoolbox self-test fails",
			setup: func(f *rtcDarwinProbeFixture) {
				f.selfErrs[rtcVideoEncoderVideoToolbox] = errRTCVideoEncoderRejected
			},
			want:      rtcVideoEncoderLibX264,
			wantCalls: []string{rtcVideoEncoderVideoToolbox, rtcVideoEncoderLibX264},
		},
		{
			name: "libx264 when videotoolbox is not built in",
			setup: func(f *rtcDarwinProbeFixture) {
				f.list = darwinEncoderList("libx264")
			},
			want:      rtcVideoEncoderLibX264,
			wantCalls: []string{rtcVideoEncoderLibX264},
		},
		{
			name: "cdp when all self-tests fail",
			setup: func(f *rtcDarwinProbeFixture) {
				f.selfErrs[rtcVideoEncoderVideoToolbox] = errRTCVideoEncoderRejected
				f.selfErrs[rtcVideoEncoderLibX264] = errRTCVideoEncoderRejected
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: []string{rtcVideoEncoderVideoToolbox, rtcVideoEncoderLibX264},
		},
		{
			name: "cdp when videotoolbox fails and libx264 is missing",
			setup: func(f *rtcDarwinProbeFixture) {
				f.list = darwinEncoderList("h264_videotoolbox")
				f.selfErrs[rtcVideoEncoderVideoToolbox] = errRTCVideoEncoderRejected
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: []string{rtcVideoEncoderVideoToolbox},
		},
		{
			name: "cdp when no h264 encoder is built in",
			setup: func(f *rtcDarwinProbeFixture) {
				f.list = "Encoders:\n V..... = Video\n ------\n V....D libx265              HEVC only\n"
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: nil,
		},
		{
			name: "cdp when encoder list fails",
			setup: func(f *rtcDarwinProbeFixture) {
				f.listErr = os.ErrPermission
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRTCDarwinProbeFixture(t, tc.setup)
			selection := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
			if selection.Kind != tc.want {
				t.Fatalf("selection kind = %q, want %q", selection.Kind, tc.want)
			}
			if tc.want == rtcVideoEncoderCDP && selection.Start != nil {
				t.Fatal("CDP fallback returned an encoder starter")
			}
			if tc.want != rtcVideoEncoderCDP && selection.Start == nil {
				t.Fatal("selected encoder has no starter")
			}
			calls := f.calls()
			if len(calls) != len(tc.wantCalls) {
				t.Fatalf("self-test calls = %v, want %v", calls, tc.wantCalls)
			}
			for i := range calls {
				if calls[i] != tc.wantCalls[i] {
					t.Fatalf("self-test calls = %v, want %v", calls, tc.wantCalls)
				}
			}
		})
	}
}

func TestRTCDarwinProbeUsesFixedPathsNeverPATH(t *testing.T) {
	f := newRTCDarwinProbeFixture(t, nil)
	// Put an executable ffmpeg on PATH; the probe must ignore it and only check the fixed path list.
	binDir := t.TempDir()
	fakeOnPath := filepath.Join(binDir, "ffmpeg")
	if err := os.WriteFile(fakeOnPath, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	missing := filepath.Join(t.TempDir(), "fixed-missing")
	rtcDarwinFFmpegPaths = []string{missing}
	rtcDarwinProbe = &rtcDarwinEncoderProbe{}
	selection := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if selection.Kind != rtcVideoEncoderCDP {
		t.Fatalf("selection kind = %q, want cdp without a fixed-path ffmpeg", selection.Kind)
	}
	if got := f.listCalls.Load(); got != 0 {
		t.Fatalf("list calls = %d, want 0 (PATH must not be searched)", got)
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Fatalf("self-test calls = %v, want none", calls)
	}
}

func TestRTCDarwinProbeCachesSuccessAndRetriesFailure(t *testing.T) {
	f := newRTCDarwinProbeFixture(t, nil)
	first := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if first.Kind != rtcVideoEncoderVideoToolbox || f.listCalls.Load() != 1 {
		t.Fatalf("first selection = %q with %d list calls", first.Kind, f.listCalls.Load())
	}
	f.now = f.now.Add(24 * time.Hour)
	second := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if second.Kind != rtcVideoEncoderVideoToolbox || f.listCalls.Load() != 1 {
		t.Fatalf("cached selection = %q with %d list calls, want one probe", second.Kind, f.listCalls.Load())
	}
	// Changing the ffmpeg file invalidates the cached key.
	if err := os.WriteFile(f.path, []byte("fake ffmpeg upgraded"), 0o755); err != nil {
		t.Fatal(err)
	}
	third := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if third.Kind != rtcVideoEncoderVideoToolbox || f.listCalls.Load() != 2 {
		t.Fatalf("post-upgrade selection = %q with %d list calls, want two probes", third.Kind, f.listCalls.Load())
	}

	// A failed probe is cached for rtcDarwinProbeRetry and retried after it.
	fail := newRTCDarwinProbeFixture(t, func(f *rtcDarwinProbeFixture) {
		f.list = darwinEncoderList("h264_videotoolbox")
		f.selfErrs[rtcVideoEncoderVideoToolbox] = errRTCVideoEncoderRejected
	})
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderCDP {
		t.Fatalf("failed selection = %q, want cdp", got)
	}
	if fail.listCalls.Load() != 1 {
		t.Fatalf("list calls after failure = %d, want 1", fail.listCalls.Load())
	}
	fail.now = fail.now.Add(30 * time.Second)
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderCDP || fail.listCalls.Load() != 1 {
		t.Fatalf("cached failure = %q with %d list calls, want cdp cached", got, fail.listCalls.Load())
	}
	fail.now = fail.now.Add(31 * time.Second)
	fail.list = darwinEncoderList("libx264")
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderLibX264 {
		t.Fatalf("retried selection = %q, want libx264", got)
	}
	if fail.listCalls.Load() != 2 {
		t.Fatalf("list calls after retry = %d, want 2", fail.listCalls.Load())
	}
}

func TestRTCDarwinProbeTimeoutIsBounded(t *testing.T) {
	newRTCDarwinProbeFixture(t, func(f *rtcDarwinProbeFixture) {
		f.selfBlock = true
	})
	rtcDarwinProbeWait = 40 * time.Millisecond
	start := time.Now()
	selection := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	elapsed := time.Since(start)
	if selection.Kind != rtcVideoEncoderCDP || selection.Start != nil {
		t.Fatalf("timed-out probe selection = %+v, want cdp", selection)
	}
	if elapsed > time.Second {
		t.Fatalf("probe took %s, want bounded by %s", elapsed, 40*time.Millisecond)
	}
}

func TestRTCDarwinProbeConcurrentSerialized(t *testing.T) {
	f := newRTCDarwinProbeFixture(t, nil)
	var wg sync.WaitGroup
	results := make([]string, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind
		}(i)
	}
	wg.Wait()
	for i, kind := range results {
		if kind != rtcVideoEncoderVideoToolbox {
			t.Fatalf("goroutine %d selection = %q, want videotoolbox", i, kind)
		}
	}
	if got := f.listCalls.Load(); got != 1 {
		t.Fatalf("list calls = %d, want one serialized probe", got)
	}
}

func TestRTCDarwinProbeRealHostIsBounded(t *testing.T) {
	oldProbe := rtcDarwinProbe
	oldWait := rtcDarwinProbeWait
	t.Cleanup(func() {
		rtcDarwinProbe = oldProbe
		rtcDarwinProbeWait = oldWait
	})
	rtcDarwinProbe = &rtcDarwinEncoderProbe{}
	rtcDarwinProbeWait = 5 * time.Second
	start := time.Now()
	selection := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	elapsed := time.Since(start)
	if elapsed > rtcDarwinProbeWait+2*time.Second {
		t.Fatalf("real-host probe took %s, want bounded by %s", elapsed, rtcDarwinProbeWait)
	}
	switch selection.Kind {
	case rtcVideoEncoderVideoToolbox, rtcVideoEncoderLibX264:
		if selection.Start == nil {
			t.Fatalf("real-host selection %q has no starter", selection.Kind)
		}
	case rtcVideoEncoderCDP:
		if selection.Start != nil {
			t.Fatal("real-host cdp selection has a starter")
		}
	default:
		t.Fatalf("real-host selection kind = %q", selection.Kind)
	}
	// A second selection uses the cached answer within the same bound.
	again := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if again.Kind != selection.Kind {
		t.Fatalf("cached real-host selection = %q, want %q", again.Kind, selection.Kind)
	}
}

func TestRTCDarwinSelfTestUsesRuntimeArgs(t *testing.T) {
	old := rtcDarwinFFmpegArgs
	t.Cleanup(func() { rtcDarwinFFmpegArgs = old })
	var gotKind string
	var gotCfg rtcVideoConfig
	rtcDarwinFFmpegArgs = func(kind string, cfg rtcVideoConfig) []string {
		gotKind, gotCfg = kind, cfg
		return []string{"-version"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The missing executable fails after the self-test built its argv through the runtime builder.
	_ = defaultRTCDarwinSelfTest(ctx, filepath.Join(t.TempDir(), "missing-ffmpeg"), rtcVideoEncoderVideoToolbox, rtcDarwinProbeVideoConfig())
	if gotKind != rtcVideoEncoderVideoToolbox {
		t.Fatalf("self-test kind = %q, want %q", gotKind, rtcVideoEncoderVideoToolbox)
	}
	if gotCfg.MaxWidth != 256 || gotCfg.MaxHeight != 144 || gotCfg.FPS != 30 || gotCfg.BitrateKbps != 500 {
		t.Fatalf("self-test config = %+v, want the bounded probe config", gotCfg)
	}
}

func rtcDarwinTestArgsContain(args []string, seq ...string) bool {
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

func rtcDarwinIndexOfArg(args []string, want string) int {
	for i, arg := range args {
		if arg == want {
			return i
		}
	}
	return -1
}

func rtcDarwinArgValue(args []string, name string) string {
	i := rtcDarwinIndexOfArg(args, name)
	if i < 0 || i+1 >= len(args) {
		return ""
	}
	return args[i+1]
}

func TestRTCDarwinFFmpegArgsBoundedAndArgvOnly(t *testing.T) {
	huge := rtcVideoConfig{MaxWidth: 9999, MaxHeight: 9999, FPS: 999, BitrateKbps: 99999}
	for _, kind := range []string{rtcVideoEncoderVideoToolbox, rtcVideoEncoderLibX264} {
		t.Run(kind, func(t *testing.T) {
			args := buildRTCDarwinFFmpegArgs(kind, huge)
			for _, arg := range args {
				switch arg {
				case "sh", "bash", "-c":
					t.Fatalf("%s args use a shell: %v", kind, args)
				}
			}
			for _, want := range [][]string{
				{"-hide_banner", "-loglevel", "error", "-nostdin"},
				{"-f", "image2pipe", "-vcodec", "mjpeg", "-framerate", "60", "-i", "pipe:0"},
				{"-b:v", "8000k", "-maxrate", "8000k", "-bufsize", "16000k"},
				{"-g", "60", "-bf", "0"},
				{"-profile:v", "baseline"},
				{"-bsf:v", "dump_extra=freq=keyframe"},
				{"-f", "h264", "pipe:1"},
			} {
				if !rtcDarwinTestArgsContain(args, want...) {
					t.Fatalf("%s args %v lack %v", kind, args, want)
				}
			}
			scale := "scale='max(2,trunc(min(3840,iw)/2)*2)':'max(2,trunc(min(2400,ih)/2)*2)':force_original_aspect_ratio=decrease:force_divisible_by=2"
			switch kind {
			case rtcVideoEncoderVideoToolbox:
				if !rtcDarwinTestArgsContain(args, "-c:v", "h264_videotoolbox", "-realtime", "true", "-prio_speed", "true", "-allow_sw", "0") {
					t.Fatalf("videotoolbox args = %v", args)
				}
				if got := rtcDarwinArgValue(args, "-vf"); got != scale+",format=nv12" {
					t.Fatalf("videotoolbox -vf = %q, want %q", got, scale+",format=nv12")
				}
			case rtcVideoEncoderLibX264:
				if !rtcDarwinTestArgsContain(args, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-threads", "1", "-x264-params", "repeat-headers=1") {
					t.Fatalf("libx264 args = %v", args)
				}
				if got := rtcDarwinArgValue(args, "-vf"); got != scale+",format=yuv420p" {
					t.Fatalf("libx264 -vf = %q, want %q", got, scale+",format=yuv420p")
				}
			}
		})
	}
}

var rtcDarwinScalePattern = regexp.MustCompile(`^scale='max\(2,trunc\(min\(([0-9]+),iw\)/2\)\*2\)':'max\(2,trunc\(min\(([0-9]+),ih\)/2\)\*2\)':force_original_aspect_ratio=decrease:force_divisible_by=2$`)

func rtcDarwinParseScale(tb interface{ Fatalf(string, ...any) }, filter string) (int, int) {
	m := rtcDarwinScalePattern.FindStringSubmatch(filter)
	if m == nil {
		tb.Fatalf("scale filter %q lacks the even-dimension clamp", filter)
	}
	w, err := strconv.Atoi(m[1])
	if err != nil {
		tb.Fatalf("scale width: %v", err)
	}
	h, err := strconv.Atoi(m[2])
	if err != nil {
		tb.Fatalf("scale height: %v", err)
	}
	return w, h
}

func rtcDarwinExpectedTarget(bound, input int) int {
	m := bound
	if input < m {
		m = input
	}
	target := (m / 2) * 2
	if target < 2 {
		target = 2
	}
	return target
}

// rtcDarwinScaleOutput mirrors ffmpeg's scale filter with force_original_aspect_ratio=decrease and
// force_divisible_by=2 for a target width and height.
func rtcDarwinScaleOutput(iw, ih, targetW, targetH int) (int, int) {
	if iw <= 0 || ih <= 0 || targetW <= 0 || targetH <= 0 {
		return 0, 0
	}
	factor := math.Min(float64(targetW)/float64(iw), float64(targetH)/float64(ih))
	w := int(math.Floor(float64(iw) * factor))
	h := int(math.Floor(float64(ih) * factor))
	if w > targetW {
		w = targetW
	}
	if h > targetH {
		h = targetH
	}
	w -= w % 2
	h -= h % 2
	return w, h
}

func TestRTCDarwinScaleFilterEvenOnOddViewports(t *testing.T) {
	cases := []struct {
		name   string
		cfg    rtcVideoConfig
		iw, ih int
	}{
		{"odd config and odd landscape input", rtcVideoConfig{MaxWidth: 1279, MaxHeight: 721}, 1279, 721},
		{"odd config wider input", rtcVideoConfig{MaxWidth: 1279, MaxHeight: 721}, 1281, 719},
		{"odd config smaller odd input", rtcVideoConfig{MaxWidth: 1279, MaxHeight: 721}, 641, 361},
		{"odd portrait input", rtcVideoConfig{MaxWidth: 1281, MaxHeight: 719}, 721, 1281},
		{"clamped below minimum odd config", rtcVideoConfig{MaxWidth: 63, MaxHeight: 63}, 65, 65},
		{"clamped above maximum odd input", rtcVideoConfig{MaxWidth: 9999, MaxHeight: 9999}, 3839, 2399},
		{"square odd input", rtcVideoConfig{MaxWidth: 641, MaxHeight: 641}, 333, 333},
	}
	for _, tc := range cases {
		for _, kind := range []string{rtcVideoEncoderVideoToolbox, rtcVideoEncoderLibX264} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				args := buildRTCDarwinFFmpegArgs(kind, tc.cfg)
				vf := rtcDarwinArgValue(args, "-vf")
				scale := strings.SplitN(vf, ",format=", 2)[0]
				boundW, boundH := rtcDarwinParseScale(t, scale)
				ncfg := tc.cfg.normalized()
				wantW := rtcDarwinClampInt(ncfg.MaxWidth, 64, 3840)
				wantH := rtcDarwinClampInt(ncfg.MaxHeight, 64, 2400)
				if boundW != wantW || boundH != wantH {
					t.Fatalf("scale bounds = %dx%d, want %dx%d", boundW, boundH, wantW, wantH)
				}
				targetW := rtcDarwinExpectedTarget(boundW, tc.iw)
				targetH := rtcDarwinExpectedTarget(boundH, tc.ih)
				if targetW%2 != 0 || targetH%2 != 0 || targetW < 2 || targetH < 2 {
					t.Fatalf("scale targets = %dx%d, want even and >= 2", targetW, targetH)
				}
				if targetW > wantW || targetH > wantH || targetW > tc.iw || targetH > tc.ih {
					t.Fatalf("scale targets %dx%d exceed bounds %dx%d or odd input %dx%d", targetW, targetH, wantW, wantH, tc.iw, tc.ih)
				}
				outW, outH := rtcDarwinScaleOutput(tc.iw, tc.ih, targetW, targetH)
				if outW%2 != 0 || outH%2 != 0 || outW < 2 || outH < 2 {
					t.Fatalf("scaled output %dx%d for input %dx%d is not even and >= 2", outW, outH, tc.iw, tc.ih)
				}
				if outW > wantW || outH > wantH || outW > tc.iw || outH > tc.ih || outW > targetW || outH > targetH {
					t.Fatalf("scaled output %dx%d exceeds bounds %dx%d, targets %dx%d or input %dx%d", outW, outH, wantW, wantH, targetW, targetH, tc.iw, tc.ih)
				}
			})
		}
	}
}

func TestRTCDarwinArgsRapidOddViewports(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxW := 2*rapid.IntRange(0, 4500).Draw(rt, "max_w") + 1
		maxH := 2*rapid.IntRange(0, 3000).Draw(rt, "max_h") + 1
		fps := rapid.IntRange(-5, 120).Draw(rt, "fps")
		kbps := rapid.IntRange(-100, 12000).Draw(rt, "kbps")
		// Odd input dimensions with a realistic viewport aspect ratio between 1:4 and 4:1.
		baseW := 2*rapid.IntRange(8, 950).Draw(rt, "base_w") + 1
		lowH := baseW / 4
		if lowH < 17 {
			lowH = 17
		}
		highH := baseW * 4
		if highH > 3841 {
			highH = 3841
		}
		if highH < lowH {
			highH = lowH
		}
		ih := 2*rapid.IntRange((lowH-1)/2, (highH-1)/2).Draw(rt, "ih") + 1
		iw := baseW
		kind := rapid.SampledFrom([]string{rtcVideoEncoderVideoToolbox, rtcVideoEncoderLibX264}).Draw(rt, "kind")

		cfg := rtcVideoConfig{MaxWidth: maxW, MaxHeight: maxH, FPS: fps, BitrateKbps: kbps}
		args := rtcDarwinFFmpegArgs(kind, cfg)
		ncfg := cfg.normalized()
		wantW := rtcDarwinClampInt(ncfg.MaxWidth, 64, 3840)
		wantH := rtcDarwinClampInt(ncfg.MaxHeight, 64, 2400)
		wantFPS := rtcDarwinClampInt(ncfg.FPS, 1, 60)
		wantKbps := rtcDarwinClampInt(ncfg.BitrateKbps, 100, 8000)
		if !rtcDarwinTestArgsContain(args, "-framerate", strconv.Itoa(wantFPS), "-i", "pipe:0") {
			rt.Fatalf("args lack clamped framerate %d: %v", wantFPS, args)
		}
		if !rtcDarwinTestArgsContain(args, "-g", strconv.Itoa(wantFPS), "-bf", "0") {
			rt.Fatalf("args lack keyframe interval %d and zero B-frames: %v", wantFPS, args)
		}
		bitrate := fmt.Sprintf("%dk", wantKbps)
		if !rtcDarwinTestArgsContain(args, "-b:v", bitrate, "-maxrate", bitrate, "-bufsize", fmt.Sprintf("%dk", wantKbps*2)) {
			rt.Fatalf("args lack clamped bitrate %s: %v", bitrate, args)
		}
		if !rtcDarwinTestArgsContain(args, "-profile:v", "baseline") ||
			!rtcDarwinTestArgsContain(args, "-bsf:v", "dump_extra=freq=keyframe") ||
			!rtcDarwinTestArgsContain(args, "-f", "h264", "pipe:1") {
			rt.Fatalf("args lack baseline Annex B output flags: %v", args)
		}
		vf := rtcDarwinArgValue(args, "-vf")
		scale := strings.SplitN(vf, ",format=", 2)[0]
		boundW, boundH := rtcDarwinParseScale(rt, scale)
		if boundW != wantW || boundH != wantH {
			rt.Fatalf("scale bounds = %dx%d, want %dx%d", boundW, boundH, wantW, wantH)
		}
		targetW := rtcDarwinExpectedTarget(boundW, iw)
		targetH := rtcDarwinExpectedTarget(boundH, ih)
		if targetW%2 != 0 || targetH%2 != 0 || targetW < 2 || targetH < 2 {
			rt.Fatalf("scale targets = %dx%d, want even and >= 2", targetW, targetH)
		}
		if targetW > wantW || targetH > wantH {
			rt.Fatalf("scale targets %dx%d exceed bounds %dx%d", targetW, targetH, wantW, wantH)
		}
		if iw >= 2 && (targetW > iw || targetH > ih) {
			rt.Fatalf("scale targets %dx%d exceed odd input %dx%d", targetW, targetH, iw, ih)
		}
		if iw >= 2 && ih >= 2 {
			outW, outH := rtcDarwinScaleOutput(iw, ih, targetW, targetH)
			if outW%2 != 0 || outH%2 != 0 || outW < 2 || outH < 2 {
				rt.Fatalf("scaled output %dx%d for odd input %dx%d is not even and >= 2", outW, outH, iw, ih)
			}
			if outW > wantW || outH > wantH || outW > iw || outH > ih {
				rt.Fatalf("scaled output %dx%d exceeds bounds %dx%d or input %dx%d", outW, outH, wantW, wantH, iw, ih)
			}
		}
	})
}

func appendDarwinTestNAL(buf *bytes.Buffer, startCode []byte, nal []byte) {
	buf.Write(startCode)
	buf.Write(nal)
}

func TestRTCDarwinH264ParserGroupsAccessUnits(t *testing.T) {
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
	appendDarwinTestNAL(&stream, four, sps)
	appendDarwinTestNAL(&stream, three, pps)
	appendDarwinTestNAL(&stream, four, idr)
	appendDarwinTestNAL(&stream, four, pFrame)
	appendDarwinTestNAL(&stream, three, sliceA)
	appendDarwinTestNAL(&stream, four, sliceB)
	appendDarwinTestNAL(&stream, four, aud)
	appendDarwinTestNAL(&stream, four, idr2)
	data := stream.Bytes()

	parser := newRTCDarwinH264Parser(1024)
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
		for _, nal := range rtcDarwinSplitAnnexBNALs(unit) {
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
	if !bytes.Contains(units[2], sliceA) || !bytes.Contains(units[2], sliceB) {
		t.Fatalf("multi-slice unit = %x, want both slices", units[2])
	}

	// A single NAL larger than the bound fails closed.
	tiny := newRTCDarwinH264Parser(8)
	oversized := append(append([]byte{}, four...), 0x65)
	oversized = append(oversized, bytes.Repeat([]byte{0xaa}, 16)...)
	if _, err := tiny.Feed(oversized); !errors.Is(err, errRTCVideoSampleTooLarge) {
		t.Fatalf("oversized NAL error = %v, want sample-too-large", err)
	}
}

func TestRTCDarwinH264FirstMBIsZero(t *testing.T) {
	if _, ok := rtcDarwinH264FirstMBIsZero([]byte{0x65}); ok {
		t.Fatal("header-only NAL reported a parsed slice")
	}
	if zero, ok := rtcDarwinH264FirstMBIsZero([]byte{0x65, 0x80}); !ok || !zero {
		t.Fatalf("leading-one first_mb = %t/%t, want zero/true", zero, ok)
	}
	if zero, ok := rtcDarwinH264FirstMBIsZero([]byte{0x41, 0x10}); !ok || zero {
		t.Fatalf("second-slice first_mb = %t/%t, want nonzero/true", zero, ok)
	}
}

func TestRTCDarwinValidateH264ProbeOutput(t *testing.T) {
	var valid bytes.Buffer
	appendDarwinTestNAL(&valid, []byte{0, 0, 0, 1}, []byte{0x67, 0x42, 0xe0, 0x1f})
	appendDarwinTestNAL(&valid, []byte{0, 0, 0, 1}, []byte{0x68, 0xce})
	appendDarwinTestNAL(&valid, []byte{0, 0, 0, 1}, []byte{0x65, 0x88, 0x84})
	if err := rtcDarwinValidateH264ProbeOutput(valid.Bytes()); err != nil {
		t.Fatalf("valid output rejected: %v", err)
	}
	var noPPS bytes.Buffer
	appendDarwinTestNAL(&noPPS, []byte{0, 0, 0, 1}, []byte{0x67, 0x42, 0xe0, 0x1f})
	appendDarwinTestNAL(&noPPS, []byte{0, 0, 0, 1}, []byte{0x65, 0x88, 0x84})
	if err := rtcDarwinValidateH264ProbeOutput(noPPS.Bytes()); err == nil {
		t.Fatal("output without PPS accepted")
	}
	if err := rtcDarwinValidateH264ProbeOutput(nil); err == nil {
		t.Fatal("empty output accepted")
	}
}

// rtcDarwinTestNAL is one generated NAL unit for the property tests. Its bytes avoid 0x00 so no accidental start
// code can appear inside a NAL body.
type rtcDarwinTestNAL struct {
	nalType byte
	nal     []byte
}

func rtcDarwinDrawNAL(rt *rapid.T, label string) rtcDarwinTestNAL {
	nalType := rapid.SampledFrom([]byte{1, 5, 6, 7, 8, 9}).Draw(rt, label+"_type")
	length := rapid.IntRange(1, 8).Draw(rt, label+"_len")
	nal := make([]byte, 0, length+1)
	nal = append(nal, 0x60|nalType)
	for i := 0; i < length; i++ {
		nal = append(nal, byte(rapid.IntRange(0x10, 0xfe).Draw(rt, fmt.Sprintf("%s_byte_%d", label, i))))
	}
	if nalType == 1 || nalType == 5 {
		firstMBZero := rapid.Bool().Draw(rt, label+"_first_mb_zero")
		second := nal[1] & 0x7f
		if firstMBZero {
			second |= 0x80
		} else {
			second |= 0x40
		}
		nal[1] = second
	}
	return rtcDarwinTestNAL{nalType: nalType, nal: nal}
}

// rtcDarwinReferenceAUs groups NALs into access units with the same boundary rules as rtcDarwinH264Parser and emits
// each unit with four-byte start codes.
func rtcDarwinReferenceAUs(nals []rtcDarwinTestNAL) [][]byte {
	var aus [][]byte
	var cur []byte
	hasVCL := false
	flush := func() {
		if len(cur) > 0 {
			aus = append(aus, cur)
			cur = nil
			hasVCL = false
		}
	}
	for _, item := range nals {
		if len(cur) > 0 {
			boundary := false
			switch item.nalType {
			case 9:
				boundary = true
			case 1, 5:
				if hasVCL {
					isZero, ok := rtcDarwinH264FirstMBIsZero(item.nal)
					boundary = !ok || isZero
				}
			case 6, 7, 8:
				boundary = hasVCL
			}
			if boundary {
				flush()
			}
		}
		cur = append(cur, 0, 0, 0, 1)
		cur = append(cur, item.nal...)
		if item.nalType == 1 || item.nalType == 5 {
			hasVCL = true
		}
	}
	flush()
	return aus
}

func TestRTCDarwinH264ParserRapidSplitsAndBounds(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(1, 20).Draw(rt, "count")
		nals := make([]rtcDarwinTestNAL, 0, count)
		var stream bytes.Buffer
		for i := 0; i < count; i++ {
			item := rtcDarwinDrawNAL(rt, fmt.Sprintf("nal_%d", i))
			nals = append(nals, item)
			if rapid.Bool().Draw(rt, fmt.Sprintf("four_byte_%d", i)) {
				stream.Write([]byte{0, 0, 0, 1})
			} else {
				stream.Write([]byte{0, 0, 1})
			}
			stream.Write(item.nal)
		}
		data := stream.Bytes()
		want := rtcDarwinReferenceAUs(nals)
		if len(want) == 0 {
			rt.Fatal("reference produced no access units")
		}

		chunk := rapid.IntRange(1, 9).Draw(rt, "chunk")
		parser := newRTCDarwinH264Parser(rtcVideoMaxSampleBytes)
		var got [][]byte
		for pos := 0; pos < len(data); pos += chunk {
			end := pos + chunk
			if end > len(data) {
				end = len(data)
			}
			units, err := parser.Feed(data[pos:end])
			if err != nil {
				rt.Fatalf("feed at %d with chunk %d: %v", pos, chunk, err)
			}
			got = append(got, units...)
		}
		tail, err := parser.Flush()
		if err != nil {
			rt.Fatalf("flush: %v", err)
		}
		got = append(got, tail...)
		if len(got) != len(want) {
			rt.Fatalf("access units = %d, want %d", len(got), len(want))
		}
		maxAU := 0
		for i := range want {
			if !bytes.Equal(got[i], want[i]) {
				rt.Fatalf("unit %d = %x, want %x", i, got[i], want[i])
			}
			if len(want[i]) > maxAU {
				maxAU = len(want[i])
			}
		}

		// The exact bound passes; one byte less fails closed with the sample-too-large error.
		exact := newRTCDarwinH264Parser(maxAU)
		exactUnits, err := exact.Feed(data)
		if err != nil {
			rt.Fatalf("exact bound feed: %v", err)
		}
		exactTail, err := exact.Flush()
		if err != nil {
			rt.Fatalf("exact bound flush: %v", err)
		}
		exactUnits = append(exactUnits, exactTail...)
		if len(exactUnits) != len(want) {
			rt.Fatalf("exact bound access units = %d, want %d", len(exactUnits), len(want))
		}
		tight := newRTCDarwinH264Parser(maxAU - 1)
		_, feedErr := tight.Feed(data)
		var flushErr error
		if feedErr == nil {
			_, flushErr = tight.Flush()
		}
		err = feedErr
		if err == nil {
			err = flushErr
		}
		if !errors.Is(err, errRTCVideoSampleTooLarge) {
			rt.Fatalf("bound %d with largest unit %d: error = %v, want sample-too-large", maxAU-1, maxAU, err)
		}
	})
}

// TestRTCDarwinFFmpegEncoderHelperProcess is the child process the darwin FFmpeg lifecycle tests run through
// rtcDarwinFFmpegCommand. It speaks the encoder protocol (JPEG frames on stdin, Annex B H.264 access units on stdout)
// without a shell.
func TestRTCDarwinFFmpegEncoderHelperProcess(t *testing.T) {
	mode := os.Getenv("PERSONA_TEST_RTC_DARWIN_FFMPEG_HELPER")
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
		pidFile := os.Getenv("PERSONA_TEST_RTC_DARWIN_FFMPEG_PIDFILE")
		child := exec.Command(os.Args[0], "-test.run=^TestRTCDarwinFFmpegEncoderHelperProcess$", "--")
		child.Env = []string{"PERSONA_TEST_RTC_DARWIN_FFMPEG_HELPER=sleep"}
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		if pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid)+"\n"), 0o600)
		}
		select {}
	case "sleep":
		select {}
	case "sink":
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	case "eof-fail":
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(3)
	}
}

func rtcDarwinTestFFmpegCommand(t testing.TB, mode string, extraEnv ...string) func(string, []string) *exec.Cmd {
	t.Helper()
	return func(string, []string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRTCDarwinFFmpegEncoderHelperProcess$", "--")
		cmd.Env = append([]string{"PERSONA_TEST_RTC_DARWIN_FFMPEG_HELPER=" + mode}, extraEnv...)
		return cmd
	}
}

func withRTCDarwinTestFFmpegCommand(t testing.TB, command func(string, []string) *exec.Cmd) {
	t.Helper()
	old := rtcDarwinFFmpegCommand
	t.Cleanup(func() { rtcDarwinFFmpegCommand = old })
	rtcDarwinFFmpegCommand = command
}

func TestRTCDarwinFFmpegEncoderForwardsSamplesAndReapsOnClose(t *testing.T) {
	withRTCDarwinTestFFmpegCommand(t, rtcDarwinTestFFmpegCommand(t, "echo"))
	enc, err := startRTCDarwinFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, rtcDarwinProbeVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*rtcDarwinFFmpegEncoder)
	pid := raw.currentProcess().cmd.Process.Pid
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
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}

func TestRTCDarwinFFmpegEncoderUnexpectedExitReportsError(t *testing.T) {
	withRTCDarwinTestFFmpegCommand(t, rtcDarwinTestFFmpegCommand(t, "fail"))
	enc, err := startRTCDarwinFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, rtcDarwinProbeVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*rtcDarwinFFmpegEncoder)
	pid := raw.currentProcess().cmd.Process.Pid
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
	waitWithin(t, 2*time.Second, "exited encoder process reaped", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}

func TestRTCDarwinFFmpegEncoderCloseKillsProcessGroupWithoutZombie(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	withRTCDarwinTestFFmpegCommand(t, rtcDarwinTestFFmpegCommand(t, "hang", "PERSONA_TEST_RTC_DARWIN_FFMPEG_PIDFILE="+pidFile))
	enc, err := startRTCDarwinFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, rtcDarwinProbeVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*rtcDarwinFFmpegEncoder)
	parentPID := raw.currentProcess().cmd.Process.Pid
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
		return errors.Is(syscall.Kill(parentPID, 0), syscall.ESRCH)
	})
	waitWithin(t, 2*time.Second, "grandchild process group killed", func() bool {
		return errors.Is(syscall.Kill(grandchildPID, 0), syscall.ESRCH)
	})
}

func TestRTCDarwinFFmpegEncoderConcurrentWriteClose(t *testing.T) {
	withRTCDarwinTestFFmpegCommand(t, rtcDarwinTestFFmpegCommand(t, "echo"))
	for i := 0; i < 5; i++ {
		enc, err := startRTCDarwinFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, rtcDarwinProbeVideoConfig())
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

func TestStartRTCDarwinFFmpegHonorsCanceledContext(t *testing.T) {
	old := rtcDarwinFFmpegCommand
	t.Cleanup(func() { rtcDarwinFFmpegCommand = old })
	called := false
	rtcDarwinFFmpegCommand = func(string, []string) *exec.Cmd {
		called = true
		return exec.Command("/nonexistent/ffmpeg")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := startRTCDarwinFFmpeg(ctx, "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, rtcDarwinProbeVideoConfig()); !errors.Is(err, context.Canceled) {
		t.Fatalf("start with canceled context = %v, want canceled", err)
	}
	if called {
		t.Fatal("canceled start spawned the encoder command")
	}
}

func TestRTCDarwinVideoEncoderFailureDegradesOneWayToCDP(t *testing.T) {
	withRTCDarwinTestFFmpegCommand(t, rtcDarwinTestFFmpegCommand(t, "fail"))
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	svc, bridge := newRTCVideoTestService(key)
	defer svc.EndAll()
	var started atomic.Bool
	svc.rtcSelectVideo = func(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection {
		return rtcVideoEncoderSelection{
			Kind: rtcVideoEncoderVideoToolbox,
			Start: func(ctx context.Context) (rtcVideoEncoder, error) {
				started.Store(true)
				return startRTCDarwinFFmpeg(ctx, "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, cfg)
			},
		}
	}
	sdp := rtcTestVideoOfferSDP(t)
	res, err := svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 1, sdp))
	if err != nil {
		t.Fatalf("offer signal: %v", err)
	}
	if !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting || res.AnswerSDP == "" {
		t.Fatalf("video offer result = %+v, want connecting with an answer", res)
	}
	if !started.Load() {
		t.Fatal("offer did not start the darwin encoder")
	}
	if !strings.Contains(res.AnswerSDP, "m=video") || !strings.Contains(strings.ToUpper(res.AnswerSDP), "H264") {
		t.Fatalf("answer SDP lacks H.264 video media:\n%s", res.AnswerSDP)
	}
	if bridge.videoBoundCount() != 1 {
		t.Fatalf("video sink bindings = %d, want 1", bridge.videoBoundCount())
	}
	if got := bridge.deliverVideoFrame("v1", "tab-1", screenport.PreviewVideoFrame{JPEG: []byte{0xff, 0xd8, 0xff, 0xd9}, Width: 640, Height: 480}); got != 1 {
		t.Fatalf("delivered frame to %d sinks, want 1", got)
	}
	// The encoder process exits unexpectedly: the peer degrades one-way to CDP and releases the video track.
	eventually(t, "encoder failure degrades to degraded_cdp/error", func() bool {
		snap, ok := rtcPeerSnapshotForTest(svc, key)
		return ok && snap.State == nodeproto.PreviewRTCStateDegradedCDP &&
			snap.Reason == string(nodeproto.PreviewRTCFallbackError)
	})
	eventually(t, "video sink released after fallback", func() bool {
		return bridge.videoBoundCount() == 0
	})
	res, err = svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 2, sdp))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateDegradedCDP ||
		res.Transport != nodeproto.PreviewRTCTransportCDP || res.AnswerSDP != "" {
		t.Fatalf("offer after encoder failure = %+v, %v, want one-way degraded cdp", res, err)
	}
}

func TestRTCDarwinFFmpegEncoderTeardownOnServiceEndAll(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	withRTCDarwinTestFFmpegCommand(t, rtcDarwinTestFFmpegCommand(t, "hang", "PERSONA_TEST_RTC_DARWIN_FFMPEG_PIDFILE="+pidFile))
	key := rtcPeerKey{session: "v1", tab: "tab-1"}
	svc, _ := newRTCVideoTestService(key)
	var encPtr atomic.Pointer[rtcDarwinFFmpegEncoder]
	svc.rtcSelectVideo = func(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection {
		return rtcVideoEncoderSelection{
			Kind: rtcVideoEncoderVideoToolbox,
			Start: func(ctx context.Context) (rtcVideoEncoder, error) {
				enc, err := startRTCDarwinFFmpeg(ctx, "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, cfg)
				if err != nil {
					return nil, err
				}
				encPtr.Store(enc.(*rtcDarwinFFmpegEncoder))
				return enc, nil
			},
		}
	}
	res, err := svc.Signal(context.Background(), rtcVideoOffer("v1", "tab-1", 1, rtcTestVideoOfferSDP(t)))
	if err != nil || !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting {
		t.Fatalf("offer = %+v, %v", res, err)
	}
	raw := encPtr.Load()
	if raw == nil {
		t.Fatal("offer did not start the darwin encoder")
	}
	parentPID := raw.currentProcess().cmd.Process.Pid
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
	start := time.Now()
	svc.EndAll()
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("EndAll took %s, want bounded teardown", elapsed)
	}
	waitWithin(t, 2*time.Second, "encoder process reaped on EndAll", func() bool {
		return errors.Is(syscall.Kill(parentPID, 0), syscall.ESRCH)
	})
	waitWithin(t, 2*time.Second, "encoder process group killed on EndAll", func() bool {
		return errors.Is(syscall.Kill(grandchildPID, 0), syscall.ESRCH)
	})
}

func TestRTCDarwinVideoToolboxLiveSmoke(t *testing.T) {
	path := ""
	for _, candidate := range rtcDarwinFFmpegPaths {
		st, err := os.Stat(candidate)
		if err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			path = candidate
			break
		}
	}
	if path == "" {
		t.Skip("no ffmpeg at the fixed macOS paths; install ffmpeg to run the live h264_videotoolbox smoke test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := defaultRTCDarwinListEncoders(ctx, path)
	if err != nil {
		t.Fatalf("fixed-path ffmpeg %s cannot list encoders: %v", path, err)
	}
	if !hasEncoder(list, "h264_videotoolbox") {
		t.Skipf("ffmpeg at %s has no h264_videotoolbox encoder", path)
	}
	if err := defaultRTCDarwinSelfTest(ctx, path, rtcVideoEncoderVideoToolbox, rtcDarwinProbeVideoConfig()); err != nil {
		t.Skipf("h264_videotoolbox self-test is unavailable on this host: %v", err)
	}
	enc, err := startRTCDarwinFFmpeg(ctx, path, rtcVideoEncoderVideoToolbox, defaultRTCVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	frames, err := rtcDarwinProbeJPEGFrames()
	if err != nil {
		_ = enc.Close()
		t.Fatal(err)
	}
	for _, frame := range frames {
		if err := enc.WriteFrame(screenport.PreviewVideoFrame{JPEG: frame, Width: 256, Height: 144}); err != nil {
			_ = enc.Close()
			t.Fatalf("WriteFrame: %v", err)
		}
	}
	deadline := time.After(10 * time.Second)
	validated := false
	for !validated {
		select {
		case sample, ok := <-enc.Samples():
			if !ok {
				_ = enc.Close()
				t.Fatalf("samples closed before valid h264_videotoolbox output: %v", enc.Err())
			}
			if rtcDarwinValidateH264ProbeOutput(sample.Data) == nil {
				validated = true
			}
		case <-deadline:
			_ = enc.Close()
			t.Fatal("timed out waiting for valid h264_videotoolbox output")
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := enc.Err(); err != nil {
		t.Fatalf("Err after clean Close = %v", err)
	}
}

func TestRTCDarwinProbeFallsThroughFixedPaths(t *testing.T) {
	for _, tc := range []struct {
		name           string
		firstList      string
		firstListErr   error
		firstSelfErrs  map[string]error
		secondList     string
		secondSelfErrs map[string]error
		wantKind       string
		wantPath       string
		wantEncoder    string
		wantList       []string
		wantSelf       []string
	}{
		{
			name:        "first binary lacks h264 encoders",
			firstList:   darwinEncoderList("libx265"),
			secondList:  darwinEncoderList("h264_videotoolbox", "libx264"),
			wantKind:    rtcVideoEncoderVideoToolbox,
			wantPath:    "second",
			wantEncoder: "h264_videotoolbox",
			wantList:    []string{"first", "second"},
			wantSelf:    []string{"second/videotoolbox"},
		},
		{
			name:          "first binary lacks videotoolbox and its libx264 fails self-test",
			firstList:     darwinEncoderList("h264_videotoolbox"),
			firstSelfErrs: map[string]error{rtcVideoEncoderVideoToolbox: errRTCVideoEncoderRejected},
			secondList:    darwinEncoderList("libx264"),
			wantKind:      rtcVideoEncoderLibX264,
			wantPath:      "second",
			wantEncoder:   "libx264",
			wantList:      []string{"first", "second"},
			wantSelf:      []string{"first/videotoolbox", "second/libx264"},
		},
		{
			name:         "first binary encoder list fails",
			firstListErr: os.ErrPermission,
			secondList:   darwinEncoderList("libx264"),
			wantKind:     rtcVideoEncoderLibX264,
			wantPath:     "second",
			wantEncoder:  "libx264",
			wantList:     []string{"first", "second"},
			wantSelf:     []string{"second/libx264"},
		},
		{
			name:           "no fixed path has a usable encoder",
			firstList:      darwinEncoderList("libx265"),
			secondList:     darwinEncoderList("h264_videotoolbox"),
			secondSelfErrs: map[string]error{rtcVideoEncoderVideoToolbox: errRTCVideoEncoderRejected},
			wantKind:       rtcVideoEncoderCDP,
			wantList:       []string{"first", "second"},
			wantSelf:       []string{"second/videotoolbox"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRTCDarwinProbeFixture(t, nil)
			second := filepath.Join(t.TempDir(), "ffmpeg-second")
			if err := os.WriteFile(second, []byte("fake ffmpeg second"), 0o755); err != nil {
				t.Fatal(err)
			}
			missing := filepath.Join(t.TempDir(), "missing")
			rtcDarwinFFmpegPaths = []string{missing, f.path, second}
			rtcDarwinProbe = &rtcDarwinEncoderProbe{}
			names := map[string]string{f.path: "first", second: "second"}
			var mu sync.Mutex
			var listCalls, selfCalls []string
			rtcDarwinListEncoders = func(ctx context.Context, path string) (string, error) {
				mu.Lock()
				listCalls = append(listCalls, names[path])
				mu.Unlock()
				if names[path] == "first" {
					return tc.firstList, tc.firstListErr
				}
				return tc.secondList, nil
			}
			rtcDarwinEncoderSelfTest = func(ctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
				name := names[path]
				mu.Lock()
				selfCalls = append(selfCalls, name+"/"+kind)
				mu.Unlock()
				errs := tc.firstSelfErrs
				if name == "second" {
					errs = tc.secondSelfErrs
				}
				return errs[kind]
			}
			selection := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
			if selection.Kind != tc.wantKind {
				t.Fatalf("selection kind = %q, want %q", selection.Kind, tc.wantKind)
			}
			if tc.wantKind == rtcVideoEncoderCDP {
				if selection.Start != nil {
					t.Fatal("CDP fallback returned an encoder starter")
				}
			} else {
				if selection.Start == nil {
					t.Fatal("selected encoder has no starter")
				}
				var startedPath string
				var startedArgs []string
				withRTCDarwinTestFFmpegCommand(t, func(path string, args []string) *exec.Cmd {
					startedPath = path
					startedArgs = append([]string(nil), args...)
					cmd := exec.Command(os.Args[0], "-test.run=^TestRTCDarwinFFmpegEncoderHelperProcess$", "--")
					cmd.Env = []string{"PERSONA_TEST_RTC_DARWIN_FFMPEG_HELPER=sink"}
					return cmd
				})
				enc, err := selection.Start(context.Background())
				if err != nil {
					t.Fatalf("start selected encoder: %v", err)
				}
				_ = enc.Close()
				if startedPath != second {
					t.Fatalf("started encoder path = %q, want fallthrough path %q", startedPath, second)
				}
				if got := rtcDarwinArgValue(startedArgs, "-c:v"); got != tc.wantEncoder {
					t.Fatalf("started encoder = %q, want %q", got, tc.wantEncoder)
				}
			}
			mu.Lock()
			gotList := append([]string(nil), listCalls...)
			gotSelf := append([]string(nil), selfCalls...)
			mu.Unlock()
			if strings.Join(gotList, ",") != strings.Join(tc.wantList, ",") {
				t.Fatalf("encoder list calls = %v, want %v", gotList, tc.wantList)
			}
			if strings.Join(gotSelf, ",") != strings.Join(tc.wantSelf, ",") {
				t.Fatalf("self-test calls = %v, want %v", gotSelf, tc.wantSelf)
			}
		})
	}
}

func TestRTCDarwinProbeFallthroughCacheTracksEveryCandidate(t *testing.T) {
	f := newRTCDarwinProbeFixture(t, nil)
	second := filepath.Join(t.TempDir(), "ffmpeg-second")
	if err := os.WriteFile(second, []byte("fake ffmpeg second"), 0o755); err != nil {
		t.Fatal(err)
	}
	rtcDarwinFFmpegPaths = []string{f.path, second}
	rtcDarwinProbe = &rtcDarwinEncoderProbe{}
	var mu sync.Mutex
	var paths []string
	rtcDarwinListEncoders = func(ctx context.Context, path string) (string, error) {
		mu.Lock()
		paths = append(paths, path)
		mu.Unlock()
		if path == f.path {
			return darwinEncoderList("libx265"), nil
		}
		return darwinEncoderList("h264_videotoolbox"), nil
	}
	rtcDarwinEncoderSelfTest = func(ctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
		return nil
	}
	first := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	again := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if first.Kind != rtcVideoEncoderVideoToolbox || again.Kind != rtcVideoEncoderVideoToolbox {
		t.Fatalf("selections = %q, %q, want videotoolbox", first.Kind, again.Kind)
	}
	mu.Lock()
	got := append([]string(nil), paths...)
	mu.Unlock()
	if len(got) != 2 || got[0] != f.path || got[1] != second {
		t.Fatalf("list calls = %v, want one cached probe over both fixed paths", got)
	}
	// Changing the fallback file invalidates the cached answer for the whole candidate set.
	if err := os.WriteFile(second, []byte("fake ffmpeg second upgraded"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderVideoToolbox {
		t.Fatalf("post-upgrade selection = %q, want videotoolbox", got)
	}
	mu.Lock()
	pathCount := len(paths)
	mu.Unlock()
	if pathCount != 4 {
		t.Fatalf("list calls after fallback file change = %d, want 4", pathCount)
	}
}

func TestRTCDarwinProbeFailureCacheSpansAllFixedPaths(t *testing.T) {
	f := newRTCDarwinProbeFixture(t, nil)
	second := filepath.Join(t.TempDir(), "ffmpeg-second")
	if err := os.WriteFile(second, []byte("fake ffmpeg second"), 0o755); err != nil {
		t.Fatal(err)
	}
	rtcDarwinFFmpegPaths = []string{f.path, second}
	rtcDarwinProbe = &rtcDarwinEncoderProbe{}
	var mu sync.Mutex
	var paths []string
	rtcDarwinListEncoders = func(ctx context.Context, path string) (string, error) {
		mu.Lock()
		paths = append(paths, path)
		mu.Unlock()
		return darwinEncoderList("libx265"), nil
	}
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderCDP {
		t.Fatalf("selection = %q, want cdp", got)
	}
	f.now = f.now.Add(30 * time.Second)
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderCDP {
		t.Fatalf("cached selection = %q, want cdp", got)
	}
	mu.Lock()
	pathCount := len(paths)
	mu.Unlock()
	if pathCount != 2 {
		t.Fatalf("list calls while failure cached = %d, want 2", pathCount)
	}
	f.now = f.now.Add(31 * time.Second)
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderCDP {
		t.Fatalf("retried selection = %q, want cdp", got)
	}
	mu.Lock()
	pathCount = len(paths)
	mu.Unlock()
	if pathCount != 4 {
		t.Fatalf("list calls after failure retry = %d, want 4", pathCount)
	}
}

// A caller whose context is already canceled must still fall through every fixed candidate on the probe's own
// bounded deadline, select the real encoder, leave failedAt zero and cache it for later offers.
func TestRTCDarwinProbeCanceledCallerStillFallsThroughAndCaches(t *testing.T) {
	f := newRTCDarwinProbeFixture(t, nil)
	second := filepath.Join(t.TempDir(), "ffmpeg-second")
	if err := os.WriteFile(second, []byte("fake ffmpeg second"), 0o755); err != nil {
		t.Fatal(err)
	}
	rtcDarwinFFmpegPaths = []string{f.path, second}
	probe := &rtcDarwinEncoderProbe{}
	rtcDarwinProbe = probe
	var mu sync.Mutex
	var listCalls, selfCalls []string
	rtcDarwinListEncoders = func(ctx context.Context, path string) (string, error) {
		if err := ctx.Err(); err != nil {
			t.Errorf("encoder list for %s observed caller cancellation: %v", path, err)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Errorf("encoder list for %s has no bounded deadline", path)
		}
		mu.Lock()
		listCalls = append(listCalls, path)
		mu.Unlock()
		if path == second {
			return darwinEncoderList("libx264"), nil
		}
		return darwinEncoderList("libx265"), nil
	}
	rtcDarwinEncoderSelfTest = func(ctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
		if err := ctx.Err(); err != nil {
			t.Errorf("self-test for %s/%s observed caller cancellation: %v", path, kind, err)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Errorf("self-test for %s/%s has no bounded deadline", path, kind)
		}
		mu.Lock()
		selfCalls = append(selfCalls, path+"/"+kind)
		mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := selectRTCVideoEncoder(ctx, defaultRTCVideoConfig())
	if first.Kind != rtcVideoEncoderLibX264 || first.Start == nil {
		t.Fatalf("selection with already-canceled caller = %+v, want libx264 encoder", first)
	}
	if !probe.failedAt.IsZero() {
		t.Fatalf("failedAt = %v, want zero after a successful fallthrough", probe.failedAt)
	}
	// A later offer with a fresh context reuses the cached encoder without probing again.
	cached := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if cached.Kind != rtcVideoEncoderLibX264 || cached.Start == nil {
		t.Fatalf("cached selection = %+v, want libx264 encoder", cached)
	}
	if !probe.failedAt.IsZero() {
		t.Fatalf("failedAt after cached offer = %v, want zero", probe.failedAt)
	}
	var startedPath string
	withRTCDarwinTestFFmpegCommand(t, func(path string, args []string) *exec.Cmd {
		startedPath = path
		cmd := exec.Command(os.Args[0], "-test.run=^TestRTCDarwinFFmpegEncoderHelperProcess$", "--")
		cmd.Env = []string{"PERSONA_TEST_RTC_DARWIN_FFMPEG_HELPER=sink"}
		return cmd
	})
	enc, err := cached.Start(context.Background())
	if err != nil {
		t.Fatalf("start cached encoder: %v", err)
	}
	_ = enc.Close()
	if startedPath != second {
		t.Fatalf("started encoder path = %q, want fallback path %q", startedPath, second)
	}
	mu.Lock()
	gotList := append([]string(nil), listCalls...)
	gotSelf := append([]string(nil), selfCalls...)
	mu.Unlock()
	if len(gotList) != 2 || gotList[0] != f.path || gotList[1] != second {
		t.Fatalf("encoder list calls = %v, want both fixed candidates in order", gotList)
	}
	if len(gotSelf) != 1 || gotSelf[0] != second+"/"+rtcVideoEncoderLibX264 {
		t.Fatalf("self-test calls = %v, want only the second candidate", gotSelf)
	}
}

// Cancelling the caller's context while the first candidate is being probed must not stop the fallback candidate,
// which still runs under its own bounded deadline and succeeds without recording a false CDP failure.
func TestRTCDarwinProbeCallerCancelDuringCandidateStillProbesFallback(t *testing.T) {
	f := newRTCDarwinProbeFixture(t, nil)
	second := filepath.Join(t.TempDir(), "ffmpeg-second")
	if err := os.WriteFile(second, []byte("fake ffmpeg second"), 0o755); err != nil {
		t.Fatal(err)
	}
	rtcDarwinFFmpegPaths = []string{f.path, second}
	probe := &rtcDarwinEncoderProbe{}
	rtcDarwinProbe = probe
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var listCalls, selfCalls []string
	rtcDarwinListEncoders = func(pctx context.Context, path string) (string, error) {
		mu.Lock()
		listCalls = append(listCalls, path)
		mu.Unlock()
		if path == f.path {
			return darwinEncoderList("h264_videotoolbox"), nil
		}
		if err := pctx.Err(); err != nil {
			t.Errorf("fallback encoder list observed caller cancellation: %v", err)
		}
		if _, ok := pctx.Deadline(); !ok {
			t.Error("fallback encoder list has no bounded deadline")
		}
		return darwinEncoderList("libx264"), nil
	}
	rtcDarwinEncoderSelfTest = func(pctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
		mu.Lock()
		selfCalls = append(selfCalls, path+"/"+kind)
		mu.Unlock()
		if path == f.path {
			// Cancel the caller mid-probe while the first candidate is being self-tested.
			cancel()
			if err := pctx.Err(); err != nil {
				t.Errorf("first candidate self-test was cancelled by the caller: %v", err)
			}
			return errRTCVideoEncoderRejected
		}
		if err := pctx.Err(); err != nil {
			t.Errorf("fallback self-test observed caller cancellation: %v", err)
		}
		if _, ok := pctx.Deadline(); !ok {
			t.Error("fallback self-test has no bounded deadline")
		}
		return nil
	}
	selection := selectRTCVideoEncoder(ctx, defaultRTCVideoConfig())
	if selection.Kind != rtcVideoEncoderLibX264 || selection.Start == nil {
		t.Fatalf("selection after mid-probe caller cancel = %+v, want libx264 encoder", selection)
	}
	if !probe.failedAt.IsZero() {
		t.Fatalf("failedAt = %v, want zero after the fallback succeeded", probe.failedAt)
	}
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()); got.Kind != rtcVideoEncoderLibX264 || got.Start == nil {
		t.Fatalf("cached selection after mid-probe caller cancel = %+v, want libx264 encoder", got)
	}
	if !probe.failedAt.IsZero() {
		t.Fatalf("failedAt after cached offer = %v, want zero", probe.failedAt)
	}
	mu.Lock()
	gotList := append([]string(nil), listCalls...)
	gotSelf := append([]string(nil), selfCalls...)
	mu.Unlock()
	if len(gotList) != 2 || gotList[0] != f.path || gotList[1] != second {
		t.Fatalf("encoder list calls = %v, want both fixed candidates in order", gotList)
	}
	wantSelf := []string{f.path + "/" + rtcVideoEncoderVideoToolbox, second + "/" + rtcVideoEncoderLibX264}
	if len(gotSelf) != len(wantSelf) || gotSelf[0] != wantSelf[0] || gotSelf[1] != wantSelf[1] {
		t.Fatalf("self-test calls = %v, want %v", gotSelf, wantSelf)
	}
}

func TestRTCDarwinFFmpegEncoderReinitializesOnGeometryChange(t *testing.T) {
	base := rtcDarwinTestFFmpegCommand(t, "echo")
	var mu sync.Mutex
	var starts []*exec.Cmd
	var startArgs [][]string
	withRTCDarwinTestFFmpegCommand(t, func(path string, args []string) *exec.Cmd {
		cmd := base(path, args)
		mu.Lock()
		starts = append(starts, cmd)
		startArgs = append(startArgs, append([]string(nil), args...))
		mu.Unlock()
		return cmd
	})
	enc, err := startRTCDarwinFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, defaultRTCVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*rtcDarwinFFmpegEncoder)
	startCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(starts)
	}
	jpeg := []byte{0xff, 0xd8, 0xff, 0xd9}
	// Small landscape frame establishes the initial geometry without restarting.
	if err := enc.WriteFrame(screenport.PreviewVideoFrame{JPEG: jpeg, Width: 641, Height: 361}); err != nil {
		t.Fatalf("landscape WriteFrame: %v", err)
	}
	if got := startCount(); got != 1 {
		t.Fatalf("starts after first frame = %d, want 1", got)
	}
	firstProcess := raw.currentProcess()
	firstPID := firstProcess.cmd.Process.Pid
	// A repeated frame with the same geometry keeps the running process.
	if err := enc.WriteFrame(screenport.PreviewVideoFrame{JPEG: jpeg, Width: 641, Height: 361}); err != nil {
		t.Fatalf("repeated landscape WriteFrame: %v", err)
	}
	if got := startCount(); got != 1 {
		t.Fatalf("starts after same-size frame = %d, want 1", got)
	}
	if raw.currentProcess() != firstProcess {
		t.Fatal("same-size frame replaced the encoder process")
	}
	// Larger portrait frame changes both dimensions and aspect ratio: the encoder process restarts.
	portrait := screenport.PreviewVideoFrame{JPEG: jpeg, Width: 1281, Height: 1921}
	if err := enc.WriteFrame(portrait); err != nil {
		t.Fatalf("portrait WriteFrame: %v", err)
	}
	if got := startCount(); got != 2 {
		t.Fatalf("starts after landscape to larger portrait = %d, want 2", got)
	}
	secondProcess := raw.currentProcess()
	if secondProcess == firstProcess {
		t.Fatal("geometry change reused the old encoder process")
	}
	secondPID := secondProcess.cmd.Process.Pid
	if secondPID == firstPID {
		t.Fatalf("geometry change reused pid %d", firstPID)
	}
	waitWithin(t, 2*time.Second, "old encoder process reaped after resize", func() bool {
		return errors.Is(syscall.Kill(firstPID, 0), syscall.ESRCH)
	})
	// The restarted process uses the same bounded argv and its scale filter keeps even output dimensions >= 2.
	mu.Lock()
	restartedArgs := append([]string(nil), startArgs[1]...)
	mu.Unlock()
	vf := rtcDarwinArgValue(restartedArgs, "-vf")
	scale := strings.SplitN(vf, ",format=", 2)[0]
	boundW, boundH := rtcDarwinParseScale(t, scale)
	targetW := rtcDarwinExpectedTarget(boundW, portrait.Width)
	targetH := rtcDarwinExpectedTarget(boundH, portrait.Height)
	outW, outH := rtcDarwinScaleOutput(portrait.Width, portrait.Height, targetW, targetH)
	if outW%2 != 0 || outH%2 != 0 || outW < 2 || outH < 2 {
		t.Fatalf("restarted scale output %dx%d is not even and >= 2", outW, outH)
	}
	// Stable frames on the new process do not restart again and deliver samples on the shared stream.
	if err := enc.WriteFrame(portrait); err != nil {
		t.Fatalf("second portrait WriteFrame: %v", err)
	}
	if err := enc.WriteFrame(portrait); err != nil {
		t.Fatalf("third portrait WriteFrame: %v", err)
	}
	if got := startCount(); got != 2 {
		t.Fatalf("starts after stable portrait frames = %d, want 2", got)
	}
	wantUnit := []byte{0, 0, 0, 1, 0x65, 0x80, 0x01}
	select {
	case sample, ok := <-enc.Samples():
		if !ok {
			t.Fatalf("samples closed after resize: %v", enc.Err())
		}
		if !bytes.Equal(sample.Data, wantUnit) {
			t.Fatalf("sample after resize = %x, want %x", sample.Data, wantUnit)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a sample from the restarted encoder")
	}
	// A rotation back to landscape restarts again and reaps the portrait process.
	landscape := screenport.PreviewVideoFrame{JPEG: jpeg, Width: 1921, Height: 1281}
	if err := enc.WriteFrame(landscape); err != nil {
		t.Fatalf("rotated WriteFrame: %v", err)
	}
	if got := startCount(); got != 3 {
		t.Fatalf("starts after rotation = %d, want 3", got)
	}
	thirdProcess := raw.currentProcess()
	if thirdProcess == secondProcess {
		t.Fatal("rotation reused the portrait encoder process")
	}
	waitWithin(t, 2*time.Second, "portrait encoder process reaped after rotation", func() bool {
		return errors.Is(syscall.Kill(secondPID, 0), syscall.ESRCH)
	})
	thirdPID := thirdProcess.cmd.Process.Pid
	start := time.Now()
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Close after resize took %s, want bounded teardown", elapsed)
	}
	waitWithin(t, 2*time.Second, "final encoder process reaped after Close", func() bool {
		return errors.Is(syscall.Kill(thirdPID, 0), syscall.ESRCH)
	})
}

func TestRTCDarwinFFmpegEncoderGeometryChangeAfterUnexpectedExitDoesNotRestart(t *testing.T) {
	base := rtcDarwinTestFFmpegCommand(t, "eof-fail")
	var mu sync.Mutex
	spawns := 0
	withRTCDarwinTestFFmpegCommand(t, func(path string, args []string) *exec.Cmd {
		mu.Lock()
		spawns++
		mu.Unlock()
		return base(path, args)
	})
	oldHook := rtcDarwinBeforeRetireProcess
	t.Cleanup(func() { rtcDarwinBeforeRetireProcess = oldHook })
	hookJoined := false
	rtcDarwinBeforeRetireProcess = func(p *rtcDarwinFFmpegProcess) {
		// Closing the helper's stdin makes it exit with an error without any shell or signal, racing the
		// geometry-change retirement just as an external encoder crash would.
		_ = p.stdin.Close()
		select {
		case <-p.done:
			hookJoined = true
		case <-time.After(3 * time.Second):
		}
	}
	enc, err := startRTCDarwinFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, defaultRTCVideoConfig())
	if err != nil {
		t.Fatal(err)
	}
	raw := enc.(*rtcDarwinFFmpegEncoder)
	defer func() { _ = enc.Close() }()
	jpeg := []byte{0xff, 0xd8, 0xff, 0xd9}
	if err := enc.WriteFrame(screenport.PreviewVideoFrame{JPEG: jpeg, Width: 320, Height: 180}); err != nil {
		t.Fatalf("first WriteFrame: %v", err)
	}
	oldPID := raw.currentProcess().cmd.Process.Pid
	// The old process is still running, so the geometry-change frame enters reinitialize with no error yet. The
	// hook then lets the old process exit unexpectedly and waits until its pump and reaper have recorded the
	// failure, closed the shared sample stream and closed the process done channel.
	writeErr := enc.WriteFrame(screenport.PreviewVideoFrame{JPEG: jpeg, Width: 720, Height: 1280})
	if !hookJoined {
		t.Fatal("old encoder process did not exit and reap during the geometry-change frame")
	}
	if writeErr == nil {
		t.Fatal("geometry-change WriteFrame after unexpected exit succeeded, want the unexpected-exit error")
	}
	if !strings.Contains(writeErr.Error(), "exited") {
		t.Fatalf("geometry-change WriteFrame error = %v, want unexpected-exit error", writeErr)
	}
	mu.Lock()
	spawnCount := spawns
	mu.Unlock()
	if spawnCount != 1 {
		t.Fatalf("encoder process spawns = %d, want 1 (no replacement after unexpected exit)", spawnCount)
	}
	if got := raw.currentProcess(); got != nil {
		t.Fatalf("active encoder process after failed geometry change = %v, want nil", got)
	}
	select {
	case _, ok := <-enc.Samples():
		if ok {
			t.Fatal("sample delivered after unexpected exit")
		}
	case <-time.After(time.Second):
		t.Fatal("sample stream was not closed after unexpected exit")
	}
	if err := enc.Err(); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("Err = %v, want unexpected-exit error", err)
	}
	waitWithin(t, 2*time.Second, "unexpectedly exited encoder process reaped", func() bool {
		return errors.Is(syscall.Kill(oldPID, 0), syscall.ESRCH)
	})
	start := time.Now()
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close after failed geometry change took %s, want bounded teardown", elapsed)
	}
}
