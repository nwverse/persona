//go:build darwin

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

// macOS preview video encoder probe. Fixed executable paths are tried in order and each candidate must pass an
// encoder-list check plus a short bounded self-test through the exact runtime argv: hardware h264_videotoolbox,
// then software libx264, then the CDP fallback. The answer is cached by the ffmpeg file like the screen x264 probe
// in screenx264.go; a failed probe is retried only after rtcDarwinProbeRetry.

var (
	// rtcDarwinFFmpegPaths are the fixed ffmpeg locations checked in order. Never searched on PATH.
	rtcDarwinFFmpegPaths = []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/usr/bin/ffmpeg", "/bin/ffmpeg"}

	rtcDarwinProbeWait  = 5 * time.Second
	rtcDarwinProbeRetry = time.Minute
	rtcDarwinProbeNow   = time.Now

	rtcDarwinListEncoders    = defaultRTCDarwinListEncoders
	rtcDarwinEncoderSelfTest = defaultRTCDarwinSelfTest
	rtcDarwinProbe           = &rtcDarwinEncoderProbe{}
)

// rtcDarwinEncoderProbe keeps the cached encoder selection for this host. The mutex serializes concurrent probes so
// two peers never disagree about the same ffmpeg.
type rtcDarwinEncoderProbe struct {
	mu         sync.Mutex
	have       bool
	key        string
	kind       string
	ffmpegPath string
	failedAt   time.Time
}

// selectRTCVideoEncoder probes this macOS host and returns the chosen encoder or the CDP fallback. It is the
// platform implementation of rtcVideoSelector.
func selectRTCVideoEncoder(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection {
	if ctx == nil {
		ctx = context.Background()
	}
	return rtcDarwinProbe.selectEncoder(ctx, cfg)
}

func (p *rtcDarwinEncoderProbe) selectEncoder(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection {
	path, key := p.candidateKey()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := rtcDarwinProbeNow()
	retry := !p.failedAt.IsZero() && now.Sub(p.failedAt) >= rtcDarwinProbeRetry
	if p.have && key == p.key && !retry {
		return p.selectionFor(cfg)
	}
	p.have = true
	p.key = key
	p.kind, p.ffmpegPath, p.failedAt = rtcVideoEncoderCDP, "", time.Time{}
	if path == "" {
		return p.selectionFor(cfg)
	}
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rtcDarwinProbeWait)
	kind, why := p.probe(probeCtx, path)
	cancel()
	if kind == rtcVideoEncoderCDP {
		p.failedAt = rtcDarwinProbeNow()
		log.Printf("preview rtc video: %s has no usable H.264 encoder (%s)", path, why)
		return p.selectionFor(cfg)
	}
	p.kind, p.ffmpegPath = kind, path
	log.Printf("preview rtc video: using %s encoder from %s", kind, path)
	return p.selectionFor(cfg)
}

func (p *rtcDarwinEncoderProbe) selectionFor(cfg rtcVideoConfig) rtcVideoEncoderSelection {
	if p.kind == "" || p.kind == rtcVideoEncoderCDP || p.ffmpegPath == "" {
		return rtcVideoEncoderSelection{Kind: rtcVideoEncoderCDP}
	}
	kind, path := p.kind, p.ffmpegPath
	return rtcVideoEncoderSelection{
		Kind: kind,
		Start: func(ctx context.Context) (rtcVideoEncoder, error) {
			return startRTCDarwinFFmpeg(ctx, path, kind, cfg)
		},
	}
}

// candidateKey is the first executable ffmpeg at the fixed paths and the cache key of its file and mtime; both are
// empty when no executable ffmpeg exists.
func (p *rtcDarwinEncoderProbe) candidateKey() (path, key string) {
	for _, candidate := range rtcDarwinFFmpegPaths {
		st, err := os.Stat(candidate)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate, fmt.Sprintf("%s|%d|%d", candidate, st.Size(), st.ModTime().UnixNano())
	}
	return "", ""
}

// probe selects the first usable encoder in the fixed order VideoToolbox, libx264, and otherwise CDP with a reason.
func (p *rtcDarwinEncoderProbe) probe(ctx context.Context, path string) (string, string) {
	list, err := rtcDarwinListEncoders(ctx, path)
	if err != nil {
		return rtcVideoEncoderCDP, "-encoders: " + err.Error()
	}
	cfg := rtcDarwinProbeVideoConfig()
	candidates := []struct {
		kind    string
		encoder string
	}{
		{rtcVideoEncoderVideoToolbox, "h264_videotoolbox"},
		{rtcVideoEncoderLibX264, "libx264"},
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
		if err := rtcDarwinEncoderSelfTest(ctx, path, candidate.kind, cfg); err != nil {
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
