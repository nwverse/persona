package controller

import (
	"encoding/base64"
	"fmt"
	"sync"
	"time"

	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

// DefaultVideoLimits returns conservative defaults for a 16:9 desktop screen over a realtime call.
func DefaultVideoLimits() skydive.VideoLimits {
	return skydive.VideoLimits{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 4, MinFPS: 1, Queue: 3}
}

// VideoInput is a bounded, drop-oldest screen frame queue with adaptive frame rate and size/rate caps.
type VideoInput struct {
	mu          sync.Mutex
	limits      skydive.VideoLimits
	queue       []skydive.ScreenFrame
	currentFPS  int
	lastAccept  time.Time
	accepted    int
	dropped     int
	refusedSize int
	refusedFmt  int
	refusedRate int
	now         func() time.Time
}

// NewVideoInput returns a bounded video input channel.
func NewVideoInput(limits skydive.VideoLimits) *VideoInput {
	if limits.MaxWidth <= 0 {
		limits.MaxWidth = 1920
	}
	if limits.MaxHeight <= 0 {
		limits.MaxHeight = 1200
	}
	if limits.MaxBytes <= 0 {
		limits.MaxBytes = 512 << 10
	}
	if limits.MaxFPS <= 0 {
		limits.MaxFPS = 4
	}
	if limits.MinFPS <= 0 || limits.MinFPS > limits.MaxFPS {
		limits.MinFPS = 1
	}
	if limits.Queue <= 0 {
		limits.Queue = 3
	}
	return &VideoInput{limits: limits, currentFPS: limits.MaxFPS, now: time.Now}
}

// Limits returns the channel limits.
func (v *VideoInput) Limits() skydive.VideoLimits { return v.limits }

// Submit validates and enqueues a frame. When the queue is full the oldest frame is dropped (drop-oldest) and the
// adaptive rate steps down toward MinFPS; a quiet interval steps it back up toward MaxFPS.
func (v *VideoInput) Submit(frame skydive.ScreenFrame) skydive.VideoSubmitResult {
	return v.SubmitAt(frame, v.now())
}

// SubmitAt applies the frame rate limit using the supplied arrival time.
func (v *VideoInput) SubmitAt(frame skydive.ScreenFrame, now time.Time) skydive.VideoSubmitResult {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(frame.Data) == 0 || len(frame.Data) > v.limits.MaxBytes || frame.Width <= 0 || frame.Height <= 0 ||
		frame.Width > v.limits.MaxWidth || frame.Height > v.limits.MaxHeight {
		v.refusedSize++
		return skydive.VideoSubmitResult{Status: skydive.VideoRefusedSize, CurrentFPS: v.currentFPS}
	}
	if !frame.Format.Valid() {
		v.refusedFmt++
		return skydive.VideoSubmitResult{Status: skydive.VideoRefusedFormat, CurrentFPS: v.currentFPS}
	}
	if v.currentFPS < v.limits.MaxFPS && now.Sub(v.lastAccept) >= time.Second {
		v.currentFPS++
	}
	if !v.lastAccept.IsZero() {
		minGap := time.Second / time.Duration(v.currentFPS)
		if now.Sub(v.lastAccept) < minGap {
			v.refusedRate++
			return skydive.VideoSubmitResult{Status: skydive.VideoRefusedRate, CurrentFPS: v.currentFPS}
		}
	}
	var dropped *skydive.ScreenFrame
	status := skydive.VideoAccepted
	if len(v.queue) >= v.limits.Queue {
		old := v.queue[0]
		v.queue = v.queue[1:]
		dropped = &old
		v.dropped++
		status = skydive.VideoDroppedOldest
		if v.currentFPS > v.limits.MinFPS {
			v.currentFPS--
		}
	}
	v.queue = append(v.queue, frame)
	v.accepted++
	v.lastAccept = now
	return skydive.VideoSubmitResult{Status: status, DroppedFrame: dropped, CurrentFPS: v.currentFPS}
}

// Pop removes and returns the oldest queued frame.
func (v *VideoInput) Pop() (skydive.ScreenFrame, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.queue) == 0 {
		return skydive.ScreenFrame{}, false
	}
	f := v.queue[0]
	v.queue = v.queue[1:]
	return f, true
}

// Clear drops every queued frame.
func (v *VideoInput) Clear() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	n := len(v.queue)
	v.queue = nil
	return n
}

// Stats returns a counter snapshot.
func (v *VideoInput) Stats() skydive.VideoInputStats {
	v.mu.Lock()
	defer v.mu.Unlock()
	return skydive.VideoInputStats{Accepted: v.accepted, DroppedOldest: v.dropped, RefusedSize: v.refusedSize,
		RefusedFormat: v.refusedFmt, RefusedRate: v.refusedRate, CurrentFPS: v.currentFPS, Queued: len(v.queue)}
}

// DecodeVideoFrame decodes the app's base64 screen frame into a skydive.ScreenFrame.
func DecodeVideoFrame(frame, format string, width, height int, seq uint64) (skydive.ScreenFrame, error) {
	data, err := decodeBase64Frame(frame)
	if err != nil {
		return skydive.ScreenFrame{}, err
	}
	f := skydive.VideoFormat(format)
	if f == "" {
		f = skydive.VideoFormatJPEG
	}
	return skydive.ScreenFrame{Data: data, Width: width, Height: height, Format: f, Seq: seq}, nil
}

func decodeBase64Frame(s string) ([]byte, error) {
	if s == "" {
		return nil, fmt.Errorf("empty frame")
	}
	return base64.StdEncoding.DecodeString(s)
}
