//go:build !linux

package nodescreen

import "context"

// selectRTCVideoEncoder keeps the non-Linux preview video path on the CDP fallback. A platform implementation
// (for example a macOS VideoToolbox bridge) replaces this file for its GOOS and returns an rtcVideoEncoder behind
// the OS-agnostic interface in rtc_video.go.
func selectRTCVideoEncoder(context.Context, rtcVideoConfig) rtcVideoEncoderSelection {
	return rtcVideoEncoderSelection{Kind: rtcVideoEncoderCDP}
}
