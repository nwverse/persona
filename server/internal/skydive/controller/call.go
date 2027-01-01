package controller

import (
	"fmt"
	"sync"
	"time"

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

	machineMu sync.Mutex
	machine   string

	checkMu   sync.Mutex
	lastCheck time.Time
	checking  bool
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

// PopVideo takes the oldest queued frame, if any. A latched call drops queued frames instead of draining them.
func (s *Call) PopVideo() (skydive.ScreenFrame, bool) {
	if s.video == nil {
		return skydive.ScreenFrame{}, false
	}
	if callLatched(s.ctrl.Snapshot()) {
		s.ClearVideo()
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

// ClearVideo drops every queued video frame.
func (s *Call) ClearVideo() int {
	if s.video == nil {
		return 0
	}
	return s.video.Clear()
}

// SetMode applies a mode change, refreshing the lease before autopilot when needed. Emergency stop, invalid modes
// and calls already stopped or preempted clear queued frames before returning.
func (s *Call) SetMode(mode skydive.Mode, leaseEpoch, approvalRevision int64) (skydive.Report, error) {
	if !mode.Valid() {
		s.ClearVideo()
		return skydive.Report{State: s.ctrl.Snapshot()}, &skydive.Error{Code: skydive.CodeInvalidMode, Message: fmt.Sprintf("unknown mode %q", mode)}
	}
	if mode == skydive.ModeEmergencyStop {
		s.ClearVideo()
		return s.ctrl.EmergencyStop("mode set to emergency_stop"), nil
	}
	st := s.ctrl.Snapshot()
	if st.Mode == skydive.ModeEmergencyStop || st.Phase == skydive.PhaseStopped {
		s.ClearVideo()
		return skydive.Report{State: st}, &skydive.Error{Code: skydive.CodeStopped, Message: "emergency stop is latched"}
	}
	if st.HumanPreempted || st.Phase == skydive.PhasePaused {
		s.ClearVideo()
		return skydive.Report{State: st}, &skydive.Error{Code: skydive.CodePaused, Message: "co-pilot is paused after human preemption"}
	}
	if mode == skydive.ModeAutopilot && leaseEpoch > 0 && approvalRevision > 0 {
		if err := s.ctrl.BindLease(leaseEpoch, approvalRevision); err != nil {
			s.ClearVideo()
			return skydive.Report{State: s.ctrl.Snapshot()}, err
		}
	}
	report, err := s.ctrl.SetMode(mode)
	if err != nil {
		s.ClearVideo()
	}
	return report, err
}

// EmergencyStop clears queued frames and stops in-flight work.
func (s *Call) EmergencyStop(reason string) skydive.Report {
	s.ClearVideo()
	return s.ctrl.EmergencyStop(reason)
}

// HumanPreempted clears queued frames and yields control to the user.
func (s *Call) HumanPreempted(epoch int64) skydive.Report {
	s.ClearVideo()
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
	s.ClearVideo()
	s.ctrl.EmergencyStop("call ended")
}

// SetMachine records the machine this call's Skydive state belongs to.
func (s *Call) SetMachine(machine string) {
	if machine == "" {
		return
	}
	s.machineMu.Lock()
	s.machine = machine
	s.machineMu.Unlock()
}

// Machine returns the machine this call's Skydive state belongs to.
func (s *Call) Machine() string {
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	return s.machine
}

// BeginStateCheck throttles hub state reconciliation and prevents overlapping checks.
func (s *Call) BeginStateCheck(interval time.Duration) bool {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if s.checking {
		return false
	}
	now := time.Now()
	if !s.lastCheck.IsZero() && now.Sub(s.lastCheck) < interval {
		return false
	}
	s.checking = true
	s.lastCheck = now
	return true
}

// EndStateCheck releases the in-flight state check guard.
func (s *Call) EndStateCheck() {
	s.checkMu.Lock()
	s.checking = false
	s.checkMu.Unlock()
}

func callLatched(st skydive.State) bool {
	return st.Mode == skydive.ModeEmergencyStop || st.Phase != skydive.PhaseRunning || st.HumanPreempted
}

// Reconcile applies an authoritative hub state snapshot to the local controller. A stop or human preemption fires
// the interruption hook and clears queued video frames. A latched call stays fail-closed until an owner reset proves
// a strictly newer generation with a non-decreasing human epoch; stale running snapshots never clear or regress the
// local state. An unchanged autopilot applies a newer lease epoch or approval revision without regressing on stale
// values.
func (s *Call) Reconcile(st skydive.State) skydive.Report {
	if !st.Mode.Valid() {
		cur := s.ctrl.Snapshot()
		if callLatched(cur) {
			s.ClearVideo()
		}
		return skydive.Report{State: cur}
	}
	cur := s.ctrl.Snapshot()
	if st.Mode == skydive.ModeEmergencyStop || st.Phase == skydive.PhaseStopped {
		if cur.Mode == skydive.ModeEmergencyStop && cur.Phase == skydive.PhaseStopped {
			s.ClearVideo()
			return skydive.Report{State: cur}
		}
		reason := st.Reason
		if reason == "" {
			reason = "hub emergency stop"
		}
		return s.EmergencyStop(reason)
	}
	if st.HumanPreempted || st.Phase == skydive.PhasePaused {
		if st.HumanEpoch > 0 && st.HumanEpoch < cur.HumanEpoch {
			if callLatched(cur) {
				s.ClearVideo()
			}
			return skydive.Report{State: cur}
		}
		if cur.HumanPreempted && cur.Phase == skydive.PhasePaused && cur.Mode == skydive.ModeCopilot {
			s.ClearVideo()
			return skydive.Report{State: cur}
		}
		return s.HumanPreempted(st.HumanEpoch)
	}
	if st.Generation < cur.Generation || st.HumanEpoch < cur.HumanEpoch {
		if callLatched(cur) {
			s.ClearVideo()
		}
		return skydive.Report{State: cur}
	}
	if st.Generation > cur.Generation {
		s.ClearVideo()
		var leaseEpoch, approvalRevision int64
		if st.Mode == skydive.ModeAutopilot && st.LeaseEpoch > 0 && st.ApprovalRevision > 0 {
			leaseEpoch, approvalRevision = st.LeaseEpoch, st.ApprovalRevision
		}
		s.ctrl.ResetAt(st.Generation, st.HumanEpoch, leaseEpoch, approvalRevision)
		cur = s.ctrl.Snapshot()
	} else if callLatched(cur) {
		s.ClearVideo()
		return skydive.Report{State: cur}
	}
	if st.Mode != cur.Mode {
		if st.Mode == skydive.ModeAutopilot && st.LeaseEpoch > 0 && st.ApprovalRevision > 0 {
			if report, err := s.SetMode(st.Mode, st.LeaseEpoch, st.ApprovalRevision); err == nil {
				return report
			}
		} else if report, err := s.SetMode(st.Mode, 0, 0); err == nil {
			return report
		}
	} else if st.Mode == skydive.ModeAutopilot && st.LeaseEpoch > 0 && st.ApprovalRevision > 0 &&
		(st.LeaseEpoch > cur.LeaseEpoch || st.LeaseEpoch == cur.LeaseEpoch && st.ApprovalRevision > cur.ApprovalRevision) {
		if report, err := s.SetMode(st.Mode, st.LeaseEpoch, st.ApprovalRevision); err == nil {
			return report
		}
	}
	return skydive.Report{State: s.ctrl.Snapshot()}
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
