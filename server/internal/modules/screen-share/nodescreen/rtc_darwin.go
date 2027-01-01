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

// macOS preview video encoder probe. Fixed executable paths are tried in order, matching the screen x264 paths in
// screenx264.go and docs/operations/persona-link-install.md. Every existing binary is considered in order: when the
// first existing ffmpeg has no usable H.264 encoder the probe falls through to the next fixed path, and only then
// falls back to CDP. Each candidate must pass an encoder-list check plus a short bounded self-test through the exact
// runtime argv: hardware h264_videotoolbox, then software libx264. The answer is cached by the fixed files like the
// screen x264 probe; a failed probe is retried only after rtcDarwinProbeRetry.

var (
	// rtcDarwinFFmpegPaths are the fixed ffmpeg locations checked in order. Never searched on PATH. The first three
	// match screenFFmpegPaths: Homebrew on Apple silicon and on Intel, then MacPorts.
	rtcDarwinFFmpegPaths = []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/opt/local/bin/ffmpeg", "/usr/bin/ffmpeg", "/bin/ffmpeg"}

	rtcDarwinProbeWait  = 5 * time.Second
	rtcDarwinProbeRetry = time.Minute
	rtcDarwinProbeNow   = time.Now

	rtcDarwinListEncoders    = defaultRTCDarwinListEncoders
	rtcDarwinEncoderSelfTest = defaultRTCDarwinSelfTest
	rtcDarwinProbe           = &rtcDarwinEncoderProbe{}
)

// rtcDarwinEncoderProbe keeps the cached encoder selection for this host. The mutex serializes concurrent probes so
// two peers never disagree about the same ffmpeg. Every fixed candidate path is probed on its own bounded deadline
// built with context.WithoutCancel(ctx), matching the screen x264 probe in screenx264.go: caller cancellation never
// stops the fallthrough and never records a failure, while a real failure across all candidates sets failedAt and is
// retried only after rtcDarwinProbeRetry.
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

// selectEncoder returns the cached selection, or probes every existing fixed candidate in order. Each candidate runs
// strictly on context.WithTimeout(context.WithoutCancel(ctx), rtcDarwinProbeWait), so the caller's cancellation or
// deadline can neither skip a later fixed path nor poison the cache. failedAt is recorded only after every candidate
// really failed, and the probe is retried after rtcDarwinProbeRetry.
func (p *rtcDarwinEncoderProbe) selectEncoder(ctx context.Context, cfg rtcVideoConfig) rtcVideoEncoderSelection {
	candidates, key := p.candidates()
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
	if len(candidates) == 0 {
		return p.selectionFor(cfg)
	}
	var reasons []string
	for _, candidate := range candidates {
		// Each candidate gets its own bounded deadline detached from the caller so a cancelled caller or a
		// hanging binary cannot keep the probe from falling through to the next fixed path.
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rtcDarwinProbeWait)
		kind, why := p.probe(probeCtx, candidate.path)
		cancel()
		if kind != rtcVideoEncoderCDP {
			p.kind, p.ffmpegPath = kind, candidate.path
			log.Printf("preview rtc video: using %s encoder from %s", kind, candidate.path)
			return p.selectionFor(cfg)
		}
		reasons = append(reasons, fmt.Sprintf("%s: %s", candidate.path, why))
	}
	p.failedAt = rtcDarwinProbeNow()
	log.Printf("preview rtc video: no fixed ffmpeg path has a usable H.264 encoder (%s)", strings.Join(reasons, "; "))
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

// rtcDarwinProbeCandidate is one existing executable ffmpeg at the fixed paths with its file identity.
type rtcDarwinProbeCandidate struct {
	path string
	key  string
}

// candidates returns every executable ffmpeg at the fixed paths in order, together with a cache key covering all of
// them, so a change to any candidate (a brew upgrade, or a newly installed fallback) invalidates the cached answer.
// Both are empty when no executable ffmpeg exists.
func (p *rtcDarwinEncoderProbe) candidates() ([]rtcDarwinProbeCandidate, string) {
	var list []rtcDarwinProbeCandidate
	var keys []string
	for _, candidate := range rtcDarwinFFmpegPaths {
		st, err := os.Stat(candidate)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
			continue
		}
		key := fmt.Sprintf("%s|%d|%d", candidate, st.Size(), st.ModTime().UnixNano())
		list = append(list, rtcDarwinProbeCandidate{path: candidate, key: key})
		keys = append(keys, key)
	}
	return list, strings.Join(keys, "\n")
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
