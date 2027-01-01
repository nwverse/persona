//go:build linux

package nodescreen

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type rtcLinuxProbeFixture struct {
	t         *testing.T
	path      string
	list      string
	listErr   error
	va, nv    bool
	selfErrs  map[string]error
	selfBlock bool
	listCalls atomic.Int32
	selfMu    sync.Mutex
	selfCalls []string
	now       time.Time
}

func encoderList(names ...string) string {
	var b strings.Builder
	b.WriteString("Encoders:\n V..... = Video\n ------\n")
	for _, name := range names {
		b.WriteString(" V....D " + name + "             " + name + " H.264 / AVC\n")
	}
	return b.String()
}

func newRTCLinuxProbeFixture(t *testing.T, setup func(*rtcLinuxProbeFixture)) *rtcLinuxProbeFixture {
	t.Helper()
	f := &rtcLinuxProbeFixture{
		t:        t,
		list:     encoderList("h264_vaapi", "h264_nvenc", "libx264"),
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
	oldPaths := rtcLinuxFFmpegPaths
	oldVADev := rtcLinuxVAAPIDevice
	oldNVDevs := rtcLinuxNVENCDevices
	oldWait := rtcLinuxProbeWait
	oldRetry := rtcLinuxProbeRetry
	oldNow := rtcLinuxProbeNow
	oldDevice := rtcLinuxDevicePresent
	oldList := rtcLinuxListEncoders
	oldSelf := rtcLinuxEncoderSelfTest
	oldProbe := rtcLinuxProbe
	t.Cleanup(func() {
		rtcLinuxFFmpegPaths = oldPaths
		rtcLinuxVAAPIDevice = oldVADev
		rtcLinuxNVENCDevices = oldNVDevs
		rtcLinuxProbeWait = oldWait
		rtcLinuxProbeRetry = oldRetry
		rtcLinuxProbeNow = oldNow
		rtcLinuxDevicePresent = oldDevice
		rtcLinuxListEncoders = oldList
		rtcLinuxEncoderSelfTest = oldSelf
		rtcLinuxProbe = oldProbe
	})

	rtcLinuxFFmpegPaths = []string{filepath.Join(t.TempDir(), "missing"), f.path}
	rtcLinuxVAAPIDevice = "/dev/va-test"
	rtcLinuxNVENCDevices = []string{"/dev/nv-test"}
	rtcLinuxProbeNow = func() time.Time { return f.now }
	rtcLinuxDevicePresent = func(path string) bool {
		switch path {
		case "/dev/va-test":
			return f.va
		case "/dev/nv-test":
			return f.nv
		default:
			return false
		}
	}
	rtcLinuxListEncoders = func(ctx context.Context, path string) (string, error) {
		f.listCalls.Add(1)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return f.list, f.listErr
	}
	rtcLinuxEncoderSelfTest = func(ctx context.Context, path string, kind string, cfg rtcVideoConfig) error {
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
	rtcLinuxProbe = &rtcLinuxEncoderProbe{}
	return f
}

func (f *rtcLinuxProbeFixture) calls() []string {
	f.selfMu.Lock()
	defer f.selfMu.Unlock()
	return append([]string(nil), f.selfCalls...)
}

func TestRTCLinuxProbeSelectsInFixedOrder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(*rtcLinuxProbeFixture)
		want      string
		wantCalls []string
	}{
		{
			name:      "vaapi first when all pass",
			setup:     func(f *rtcLinuxProbeFixture) { f.va, f.nv = true, true },
			want:      rtcVideoEncoderVAAPI,
			wantCalls: []string{rtcVideoEncoderVAAPI},
		},
		{
			name: "nvenc when vaapi self-test fails",
			setup: func(f *rtcLinuxProbeFixture) {
				f.va, f.nv = true, true
				f.selfErrs[rtcVideoEncoderVAAPI] = errRTCVideoEncoderRejected
			},
			want:      rtcVideoEncoderNVENC,
			wantCalls: []string{rtcVideoEncoderVAAPI, rtcVideoEncoderNVENC},
		},
		{
			name: "libx264 when hardware self-tests fail",
			setup: func(f *rtcLinuxProbeFixture) {
				f.va, f.nv = true, true
				f.selfErrs[rtcVideoEncoderVAAPI] = errRTCVideoEncoderRejected
				f.selfErrs[rtcVideoEncoderNVENC] = errRTCVideoEncoderRejected
			},
			want:      rtcVideoEncoderLibX264,
			wantCalls: []string{rtcVideoEncoderVAAPI, rtcVideoEncoderNVENC, rtcVideoEncoderLibX264},
		},
		{
			name: "missing gpu devices skip hardware encoders",
			setup: func(f *rtcLinuxProbeFixture) {
				f.va, f.nv = false, false
			},
			want:      rtcVideoEncoderLibX264,
			wantCalls: []string{rtcVideoEncoderLibX264},
		},
		{
			name: "missing codec fallback to cdp",
			setup: func(f *rtcLinuxProbeFixture) {
				f.va, f.nv = true, true
				f.list = "Encoders:\n V..... = Video\n ------\n V....D libx265              HEVC only\n"
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: nil,
		},
		{
			name: "encoder list failure fallback to cdp",
			setup: func(f *rtcLinuxProbeFixture) {
				f.va, f.nv = true, true
				f.listErr = os.ErrPermission
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: nil,
		},
		{
			name: "all self-tests failing fallback to cdp",
			setup: func(f *rtcLinuxProbeFixture) {
				f.va, f.nv = true, true
				f.selfErrs[rtcVideoEncoderVAAPI] = errRTCVideoEncoderRejected
				f.selfErrs[rtcVideoEncoderNVENC] = errRTCVideoEncoderRejected
				f.selfErrs[rtcVideoEncoderLibX264] = errRTCVideoEncoderRejected
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: []string{rtcVideoEncoderVAAPI, rtcVideoEncoderNVENC, rtcVideoEncoderLibX264},
		},
		{
			name: "libx264 missing leaves cdp after failed hardware",
			setup: func(f *rtcLinuxProbeFixture) {
				f.va, f.nv = true, true
				f.list = encoderList("h264_vaapi", "h264_nvenc")
				f.selfErrs[rtcVideoEncoderVAAPI] = errRTCVideoEncoderRejected
				f.selfErrs[rtcVideoEncoderNVENC] = errRTCVideoEncoderRejected
			},
			want:      rtcVideoEncoderCDP,
			wantCalls: []string{rtcVideoEncoderVAAPI, rtcVideoEncoderNVENC},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRTCLinuxProbeFixture(t, tc.setup)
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

func TestRTCLinuxProbeUsesFixedPathsNeverPATH(t *testing.T) {
	f := newRTCLinuxProbeFixture(t, func(f *rtcLinuxProbeFixture) { f.va, f.nv = true, true })
	// Put an executable ffmpeg on PATH; the probe must ignore it and only check the fixed path list.
	binDir := t.TempDir()
	fakeOnPath := filepath.Join(binDir, "ffmpeg")
	if err := os.WriteFile(fakeOnPath, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	missing := filepath.Join(t.TempDir(), "fixed-missing")
	rtcLinuxFFmpegPaths = []string{missing}
	rtcLinuxProbe = &rtcLinuxEncoderProbe{}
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

func TestRTCLinuxProbeCachesSuccessAndRetriesFailure(t *testing.T) {
	f := newRTCLinuxProbeFixture(t, func(f *rtcLinuxProbeFixture) { f.va, f.nv = true, true })
	first := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if first.Kind != rtcVideoEncoderVAAPI || f.listCalls.Load() != 1 {
		t.Fatalf("first selection = %q with %d list calls", first.Kind, f.listCalls.Load())
	}
	f.now = f.now.Add(24 * time.Hour)
	second := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if second.Kind != rtcVideoEncoderVAAPI || f.listCalls.Load() != 1 {
		t.Fatalf("cached selection = %q with %d list calls, want one probe", second.Kind, f.listCalls.Load())
	}
	// Changing the ffmpeg file invalidates the cached key.
	if err := os.WriteFile(f.path, []byte("fake ffmpeg upgraded"), 0o755); err != nil {
		t.Fatal(err)
	}
	third := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	if third.Kind != rtcVideoEncoderVAAPI || f.listCalls.Load() != 2 {
		t.Fatalf("post-upgrade selection = %q with %d list calls, want two probes", third.Kind, f.listCalls.Load())
	}

	// A failed probe is cached for rtcLinuxProbeRetry and retried after it.
	fail := newRTCLinuxProbeFixture(t, func(f *rtcLinuxProbeFixture) {
		f.va, f.nv = false, false
		f.list = encoderList("h264_vaapi")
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
	fail.list = encoderList("libx264")
	if got := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig()).Kind; got != rtcVideoEncoderLibX264 {
		t.Fatalf("retried selection = %q, want libx264", got)
	}
	if fail.listCalls.Load() != 2 {
		t.Fatalf("list calls after retry = %d, want 2", fail.listCalls.Load())
	}
}

func TestRTCLinuxProbeTimeoutIsBounded(t *testing.T) {
	newRTCLinuxProbeFixture(t, func(f *rtcLinuxProbeFixture) {
		f.va, f.nv = true, true
		f.selfBlock = true
	})
	rtcLinuxProbeWait = 40 * time.Millisecond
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

func TestRTCLinuxProbeConcurrentSerialized(t *testing.T) {
	f := newRTCLinuxProbeFixture(t, func(f *rtcLinuxProbeFixture) {
		f.va, f.nv = false, false
	})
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
		if kind != rtcVideoEncoderLibX264 {
			t.Fatalf("goroutine %d selection = %q, want libx264", i, kind)
		}
	}
	if got := f.listCalls.Load(); got != 1 {
		t.Fatalf("list calls = %d, want one serialized probe", got)
	}
}

func TestRTCLinuxProbeRealHostIsBounded(t *testing.T) {
	oldProbe := rtcLinuxProbe
	oldWait := rtcLinuxProbeWait
	t.Cleanup(func() {
		rtcLinuxProbe = oldProbe
		rtcLinuxProbeWait = oldWait
	})
	rtcLinuxProbe = &rtcLinuxEncoderProbe{}
	rtcLinuxProbeWait = 5 * time.Second
	start := time.Now()
	selection := selectRTCVideoEncoder(context.Background(), defaultRTCVideoConfig())
	elapsed := time.Since(start)
	if elapsed > rtcLinuxProbeWait+2*time.Second {
		t.Fatalf("real-host probe took %s, want bounded by %s", elapsed, rtcLinuxProbeWait)
	}
	switch selection.Kind {
	case rtcVideoEncoderVAAPI, rtcVideoEncoderNVENC, rtcVideoEncoderLibX264:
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
