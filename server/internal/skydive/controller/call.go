package controller

import (
	"fmt"
	"sync"

	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

// Call is one voice call's Skydive co-pilot state: the mode state machine, the bounded video input channel and
// the interruption hook. It is nil for every call that did not opt in.
type Call struct {
	mu          sync.Mutex
	ctrl        *Controller
	video       *VideoInput
	caps        skydive.Capabilities
	videoWanted bool
}

// NewCall sets up the requested input channels and the initial lease.
func NewCall(caps skydive.Capabilities, videoWanted bool, mode skydive.Mode, leaseEpoch, approvalRevision int64, limits skydive.VideoLimits, onInterrupt func(skydive.InterruptKind)) *Call {
	s := &Call{ctrl: New(), caps: caps, videoWanted: videoWanted && caps.Video}
	if s.videoWanted {
		s.video = NewVideoInput(limits)
	}
	if leaseEpoch > 0 && approvalRevision > 0 {
		_ = s.ctrl.GrantLease(leaseEpoch, approvalRevision)
	}
	if mode.Valid() && mode != skydive.ModeEmergencyStop {
		_, _ = s.ctrl.SetMode(mode)
	}
	s.ctrl.SetInterruptHook(onInterrupt)
	return s
}

// Snapshot returns the current mode and lease state.
func (s *Call) Snapshot() skydive.State { return s.ctrl.Snapshot() }

// UpdateCaps records the capabilities granted by the provider.
func (s *Call) UpdateCaps(caps skydive.Capabilities) {
	s.mu.Lock()
	if caps.Provider != "" {
		s.caps = caps
	}
	s.mu.Unlock()
}

// Capabilities returns the latest negotiated channels.
func (s *Call) Capabilities() skydive.Capabilities {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.caps
}

// Options builds the start options for a reconnect.
func (s *Call) Options() *skydive.Options {
	st := s.ctrl.Snapshot()
	return &skydive.Options{Enabled: true, Mode: st.Mode, Video: s.videoWanted, Capabilities: s.Capabilities()}
}

// SubmitVideo queues a frame and reports whether the video channel exists.
func (s *Call) SubmitVideo(frame skydive.ScreenFrame) (skydive.VideoSubmitResult, bool) {
	if s.video == nil {
		return skydive.VideoSubmitResult{Status: skydive.VideoRefusedFormat}, false
	}
	return s.video.Submit(frame), true
}

// PopVideo takes the oldest queued frame, if any.
func (s *Call) PopVideo() (skydive.ScreenFrame, bool) {
	if s.video == nil {
		return skydive.ScreenFrame{}, false
	}
	return s.video.Pop()
}

// VideoStats reports channel counters, or zero values when video is off.
func (s *Call) VideoStats() skydive.VideoInputStats {
	if s.video == nil {
		return skydive.VideoInputStats{}
	}
	return s.video.Stats()
}

func (s *Call) clearVideo() int {
	if s.video == nil {
		return 0
	}
	return s.video.Clear()
}

// SetMode applies a mode change, refreshing the lease before autopilot when needed.
func (s *Call) SetMode(mode skydive.Mode, leaseEpoch, approvalRevision int64) (skydive.Report, error) {
	if mode == skydive.ModeEmergencyStop {
		return s.ctrl.EmergencyStop("mode set to emergency_stop"), nil
	}
	if mode == skydive.ModeAutopilot && leaseEpoch > 0 && approvalRevision > 0 {
		st := s.ctrl.Snapshot()
		if st.LeaseEpoch != leaseEpoch || st.ApprovalRevision != approvalRevision || st.Revoked {
			if err := s.ctrl.GrantLease(leaseEpoch, approvalRevision); err != nil {
				return skydive.Report{State: s.ctrl.Snapshot()}, err
			}
		}
	}
	return s.ctrl.SetMode(mode)
}

// EmergencyStop clears queued frames and stops in-flight work.
func (s *Call) EmergencyStop(reason string) skydive.Report {
	s.clearVideo()
	return s.ctrl.EmergencyStop(reason)
}

// HumanPreempted clears queued frames and yields control to the user.
func (s *Call) HumanPreempted(epoch int64) skydive.Report {
	s.clearVideo()
	return s.ctrl.HumanPreempted(epoch)
}

// AuthorizeBatch checks the batch against the current lease and approval.
func (s *Call) AuthorizeBatch(leaseEpoch, approvalRevision int64) error {
	return s.ctrl.AuthorizeBatch(leaseEpoch, approvalRevision)
}

// RegisterInFlight tracks the cancellation hook until the returned function runs.
func (s *Call) RegisterInFlight(cancel func()) func() {
	return s.ctrl.RegisterInFlight(cancel)
}

// Stop discards pending video and stops the call.
func (s *Call) Stop() {
	s.clearVideo()
	s.ctrl.EmergencyStop("call ended")
}

// Negotiate rejects any requested channel that the provider cannot supply.
func Negotiate(caps skydive.Capabilities, req skydive.Request) (skydive.Capabilities, error) {
	switch {
	case req.Video && !caps.Video:
		return caps, fmt.Errorf("skydive video is not supported by %s", caps.Provider)
	case req.FunctionCalling && !caps.FunctionCalling:
		return caps, fmt.Errorf("skydive function calling is not supported by %s", caps.Provider)
	case req.ToolResult && !caps.ToolResult:
		return caps, fmt.Errorf("skydive tool results are not supported by %s", caps.Provider)
	case req.Interruption && !caps.Interruption:
		return caps, fmt.Errorf("skydive interruption is not supported by %s", caps.Provider)
	case req.Mode && !caps.Mode:
		return caps, fmt.Errorf("skydive mode is not supported by %s", caps.Provider)
	}
	return caps, nil
}
