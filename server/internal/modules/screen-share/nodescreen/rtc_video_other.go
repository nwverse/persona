//go:build !linux && !darwin

package nodescreen

import "context"

// selectRTCVideoEncoder keeps the non-Linux, non-macOS preview video path on the CDP fallback. Linux and macOS
// replace this file with their fixed-path FFmpeg probes and return an rtcVideoEncoder behind the OS-agnostic
// interface in rtc_video.go.
func selectRTCVideoEncoder(context.Context, rtcVideoConfig) rtcVideoEncoderSelection {
	return rtcVideoEncoderSelection{Kind: rtcVideoEncoderCDP}
}
