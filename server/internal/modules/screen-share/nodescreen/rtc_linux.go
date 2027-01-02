//go:build linux

package nodescreen

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// Linux preview video encoder probe. Fixed executable paths are tried in order and each candidate must pass an
// encoder-list check plus a short bounded self-test through the exact runtime argv: VAAPI, then NVENC, then
// software libx264, then the CDP fallback. The answer is cached by the ffmpeg file and device presence like the
// screen x264 probe in screenx264.go; a failed probe is retried only after rtcLinuxProbeRetry.

var (
	// rtcLinuxFFmpegPaths are the fixed ffmpeg locations checked in order. Never searched on PATH.
	rtcLinuxFFmpegPaths = []string{"/usr/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/bin/ffmpeg"}
	// rtcLinuxVAAPIDevice is the standard Linux VAAPI render node.
	rtcLinuxVAAPIDevice = "/dev/dri/renderD128"
	// rtcLinuxNVENCDevices are the NVIDIA device nodes checked before an NVENC self-test.
	rtcLinuxNVENCDevices = []string{"/dev/nvidiactl", "/dev/nvidia0"}

	rtcLinuxProbeWait  = 5 * time.Second
	rtcLinuxProbeRetry = time.Minute
	rtcLinuxProbeNow   = time.Now

	rtcLinuxDevicePresent   = defaultRTCLinuxDevicePresent
	rtcLinuxListEncoders    = defaultRTCLinuxListEncoders
	rtcLinuxEncoderSelfTest = defaultRTCLinuxSelfTest
	rtcLinuxProbe           = &rtcLinuxEncoderProbe{}
)

func defaultRTCLinuxDevicePresent(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// rtcLinuxEncoderProbe keeps the cached encoder selection for this host. The mutex serializes concurrent probes so
// two peers never disagree about the same ffmpeg.
type rtcLinuxEncoderProbe struct {
	mu         sync.Mutex
	have       bool
	key        string
	kind       string
	ffmpegPath string
	failedAt   time.Time
}

// selectRTCVideoEncoder probes this Linux host and returns the chosen encoder or the CDP fallback. It is the
// platform implementation of rtcVideoSelector.
func selectRTCVideoEncoder(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection {
	if ctx == nil {
		ctx = context.Background()
	}
	return rtcLinuxProbe.selectEncoder(ctx, cfg)
}

func (p *rtcLinuxEncoderProbe) selectEncoder(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection {
	path, key := p.candidateKey()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := rtcLinuxProbeNow()
	retry := !p.failedAt.IsZero() && now.Sub(p.failedAt) >= rtcLinuxProbeRetry
	if p.have && key == p.key && !retry {
		return p.selectionFor(cfg)
	}
	p.have = true
	p.key = key
	p.kind, p.ffmpegPath, p.failedAt = rtcVideoEncoderCDP, "", time.Time{}
	if path == "" {
		return p.selectionFor(cfg)
	}
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rtcLinuxProbeWait)
	kind, why := p.probe(probeCtx, path)
	cancel()
	if kind == rtcVideoEncoderCDP {
		p.failedAt = rtcLinuxProbeNow()
		log.Printf("preview rtc video: %s has no usable H.264 encoder (%s)", path, why)
		return p.selectionFor(cfg)
	}
	p.kind, p.ffmpegPath = kind, path
	log.Printf("preview rtc video: using %s encoder from %s", kind, path)
	return p.selectionFor(cfg)
}

func (p *rtcLinuxEncoderProbe) selectionFor(cfg rtcVideoConfig) rtcVideoEncoderSelection {
	if p.kind == "" || p.kind == rtcVideoEncoderCDP || p.ffmpegPath == "" {
		return rtcVideoEncoderSelection{Kind: rtcVideoEncoderCDP}
	}
	kind, path := p.kind, p.ffmpegPath
	return rtcVideoEncoderSelection{
		Kind: kind,
		Start: func(ctx context.Context) (rtcVideoEncoder, error) {
			return startRTCLinuxFFmpeg(ctx, path, kind, cfg)
		},
	}
}

// candidateKey is the first executable ffmpeg at the fixed paths and the cache key of its file, mtime and device
// presence; both are empty when no executable ffmpeg exists.
func (p *rtcLinuxEncoderProbe) candidateKey() (path, key string) {
	for _, candidate := range rtcLinuxFFmpegPaths {
		st, err := os.Stat(candidate)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate, fmt.Sprintf("%s|%d|%d|va=%t|nv=%t",
			candidate, st.Size(), st.ModTime().UnixNano(),
			rtcLinuxVAAPIDevicePresent(), rtcLinuxNVENCDevicesPresent())
	}
	return "", ""
}

func rtcLinuxVAAPIDevicePresent() bool {
	return rtcLinuxVAAPIDevice != "" && rtcLinuxDevicePresent(rtcLinuxVAAPIDevice)
}

func rtcLinuxNVENCDevicesPresent() bool {
	for _, device := range rtcLinuxNVENCDevices {
		if device != "" && rtcLinuxDevicePresent(device) {
			return true
		}
	}
	return false
}

// probe selects the first usable encoder in the fixed order VAAPI, NVENC, libx264, and otherwise CDP with a reason.
func (p *rtcLinuxEncoderProbe) probe(ctx context.Context, path string) (string, string) {
	list, err := rtcLinuxListEncoders(ctx, path)
	if err != nil {
		return rtcVideoEncoderCDP, "-encoders: " + err.Error()
	}
	cfg := rtcProbeVideoConfig()
	candidates := []struct {
		kind    string
		encoder string
		present bool
	}{
		{rtcVideoEncoderVAAPI, "h264_vaapi", rtcLinuxVAAPIDevicePresent()},
		{rtcVideoEncoderNVENC, "h264_nvenc", rtcLinuxNVENCDevicesPresent()},
		{rtcVideoEncoderLibX264, "libx264", true},
	}
	var reasons []string
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			reasons = append(reasons, ctx.Err().Error())
			break
		}
		if !hasEncoder(list, candidate.encoder) {
			reasons = append(reasons, candidate.encoder+": not built in")
			continue
		}
		if !candidate.present {
			reasons = append(reasons, candidate.encoder+": no device")
			continue
		}
		if err := rtcLinuxEncoderSelfTest(ctx, path, candidate.kind, cfg); err != nil {
			reasons = append(reasons, candidate.encoder+": "+err.Error())
			continue
		}
		return candidate.kind, ""
	}
	if len(reasons) == 0 {
		return rtcVideoEncoderCDP, "no encoder candidate"
	}
	return rtcVideoEncoderCDP, strings.Join(reasons, "; ")
}
