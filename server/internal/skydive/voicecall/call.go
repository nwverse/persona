package voicecall

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/skydive"
	skydivectl "github.com/nwverse/persona/server/internal/skydive/controller"
)

// Call is one voice call's Skydive co-pilot state: the mode state machine, the bounded video input channel and the
// interruption wiring.
type Call struct {
	ctrl    *skydivectl.Controller
	video   *VideoInput
	capsMu  sync.Mutex
	caps    skydive.Capabilities
	wantVid bool

	machineMu sync.Mutex
	machine   string

	checkMu   sync.Mutex
	lastCheck time.Time
	checking  bool
}

// NewCall returns a call state machine with the negotiated capabilities and optional video input channel.
func NewCall(caps skydive.Capabilities, videoWanted bool, mode skydive.Mode, leaseEpoch, approvalRevision int64,
	limits skydive.VideoLimits, onInterrupt func(skydive.InterruptKind)) *Call {
	s := &Call{ctrl: skydivectl.New(), caps: caps, wantVid: videoWanted && caps.Video}
	if s.wantVid {
		s.video = NewVideoInput(limits)
	}
	if leaseEpoch > 0 && approvalRevision > 0 {
		_ = s.ctrl.GrantLease(leaseEpoch, approvalRevision)
	}
	if mode.Valid() && mode != skydive.ModeEmergencyStop {
		_, _ = s.ctrl.SetMode(mode)
	}
	s.SetInterruptHook(onInterrupt)
	return s
}

// SetInterruptHook registers the callback invoked synchronously when an interruption must cut the model turn.
func (s *Call) SetInterruptHook(fn func(skydive.InterruptKind)) {
	if fn == nil {
		s.ctrl.SetInterruptHook(nil)
		return
	}
	s.ctrl.SetInterruptHook(fn)
}

// Snapshot returns the current state.
func (s *Call) Snapshot() skydive.State { return s.ctrl.Snapshot() }

// UpdateCapabilities replaces the negotiated capabilities when the upstream grants them.
func (s *Call) UpdateCapabilities(caps skydive.Capabilities) {
	s.capsMu.Lock()
	if caps.Provider != "" {
		s.caps = caps
	}
	s.capsMu.Unlock()
}

// Capabilities returns the negotiated capabilities.
func (s *Call) Capabilities() skydive.Capabilities {
	s.capsMu.Lock()
	defer s.capsMu.Unlock()
	return s.caps
}

// Options returns the start options advertised to the upstream wire.
func (s *Call) Options() *skydive.Options {
	st := s.ctrl.Snapshot()
	s.capsMu.Lock()
	caps := s.caps
	want := s.wantVid
	s.capsMu.Unlock()
	return &skydive.Options{Enabled: true, Mode: st.Mode, Video: want, Capabilities: caps}
}

// SubmitVideo validates and queues one screen frame.
func (s *Call) SubmitVideo(frame skydive.ScreenFrame) (skydive.VideoSubmitResult, bool) {
	if s.video == nil {
		return skydive.VideoSubmitResult{Status: skydive.VideoRefusedFormat}, false
	}
	return s.video.Submit(frame), true
}

// PopVideo removes and returns the oldest queued frame.
func (s *Call) PopVideo() (skydive.ScreenFrame, bool) {
	if s.video == nil {
		return skydive.ScreenFrame{}, false
	}
	return s.video.Pop()
}

// VideoStats returns the bounded video queue's counters.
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

// SetMode switches to mode and binds leaseEpoch/approvalRevision when entering autopilot.
func (s *Call) SetMode(mode skydive.Mode, leaseEpoch, approvalRevision int64) (skydive.Report, error) {
	if mode == skydive.ModeEmergencyStop {
		s.ClearVideo()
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

// EmergencyStop latches the stopped state, clears queued frames, revokes the lease and interrupts the model turn.
func (s *Call) EmergencyStop(reason string) skydive.Report {
	s.ClearVideo()
	return s.ctrl.EmergencyStop(reason)
}

// HumanPreempted applies the native HID arbiter's physical-input preemption and clears queued frames.
func (s *Call) HumanPreempted(epoch int64) skydive.Report {
	s.ClearVideo()
	return s.ctrl.HumanPreempted(epoch)
}

// AuthorizeBatch checks batch bindings against the active lease and mode.
func (s *Call) AuthorizeBatch(leaseEpoch, approvalRevision int64) error {
	return s.ctrl.AuthorizeBatch(leaseEpoch, approvalRevision)
}

// RegisterInFlight registers an in-flight batch cancellation with the controller.
func (s *Call) RegisterInFlight(cancel func()) func() {
	return s.ctrl.RegisterInFlight(cancel)
}

// Stop tears down the call: queued frames are cleared and the controller latches stopped.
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

// Reconcile applies an authoritative hub state snapshot to the local controller. A stop or human preemption fires
// the interruption hook and clears queued video frames; a mode change or owner reset updates the local state.
func (s *Call) Reconcile(st skydive.State) skydive.Report {
	if !st.Mode.Valid() {
		cur := s.ctrl.Snapshot()
		if cur.Mode == skydive.ModeEmergencyStop || cur.Phase != skydive.PhaseRunning || cur.HumanPreempted {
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
		if cur.HumanPreempted && cur.Phase == skydive.PhasePaused && cur.Mode == skydive.ModeCopilot {
			s.ClearVideo()
			return skydive.Report{State: cur}
		}
		return s.HumanPreempted(st.HumanEpoch)
	}
	if cur.Mode == skydive.ModeEmergencyStop || cur.Phase == skydive.PhaseStopped || cur.HumanPreempted || cur.Phase == skydive.PhasePaused {
		s.ctrl.Reset()
		cur = s.ctrl.Snapshot()
	}
	if st.Mode != cur.Mode {
		if st.Mode == skydive.ModeAutopilot && st.LeaseEpoch > 0 && st.ApprovalRevision > 0 {
			if report, err := s.SetMode(st.Mode, st.LeaseEpoch, st.ApprovalRevision); err == nil {
				return report
			}
		} else if report, err := s.SetMode(st.Mode, 0, 0); err == nil {
			return report
		}
	}
	return skydive.Report{State: s.ctrl.Snapshot()}
}
