// Package controlplane is the manager-hosted Skydive control plane: per-machine co-pilot / autopilot /
// emergency-stop state, the fail-closed ControlBatch authorization gate, and the thin HTTP handlers the hub relays to
// the manager.
//
//persona:layer application
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
	skydivecore "github.com/nwverse/persona/server/internal/skydive/contract"
	skydivectl "github.com/nwverse/persona/server/internal/skydive/controller"
)

// BatchOutcome is what the host adapter reports for one ControlBatch execution.
type BatchOutcome = skydivecore.BatchOutcome

// Host is the thin seam to the existing computer.call ControlBatch channel and node capability table. The extmgr root
// implements it with its existing computerMachine/computerCall path, so this package never imports the module or
// duplicates approval, lease and protected-app checks.
type Host interface {
	// ResolveMachine returns the canonical machine id for an id, name or ssh alias. It must not allocate a controller
	// entry and must be safe to call while another path holds a per-machine lock.
	ResolveMachine(machine string) (string, bool)
	SkydiveCapable(machine string) bool
	Facts(machine string) (bool, string)
	Backend(machine string) (string, bool, string)
	Batch(ctx context.Context, machine, session, conversation, app string, batch proto.ControlBatch) ([]byte, error)
}

// Service owns one state machine per machine.
type Service struct {
	host Host

	mu          sync.Mutex
	controllers map[string]*skydivectl.Controller
}

// NewService returns a service backed by host.
func NewService(host Host) *Service {
	return &Service{host: host, controllers: map[string]*skydivectl.Controller{}}
}

func defaultState() skydivecore.State {
	return skydivecore.State{Mode: skydivecore.ModeCopilot, Phase: skydivecore.PhaseRunning}
}

func (s *Service) resolveMachine(machine string) (string, error) {
	if s.host == nil {
		return "", &skydivecore.Error{Code: skydivecore.CodeMachineNotFound, Message: "machine not found"}
	}
	canonical, ok := s.host.ResolveMachine(machine)
	if !ok || canonical == "" || !validCanonicalMachine(canonical) {
		return "", &skydivecore.Error{Code: skydivecore.CodeMachineNotFound, Message: "machine not found"}
	}
	return canonical, nil
}

// controller returns the controller for a canonical machine id, creating it in the safe co-pilot default. Callers must
// resolve the machine first so unknown ids and aliases never allocate a map entry.
func (s *Service) controller(machine string) *skydivectl.Controller {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.controllers[machine]
	if c == nil {
		c = skydivectl.New()
		s.controllers[machine] = c
	}
	return c
}

// State returns the machine's state and whether its node advertises the Skydive capability. An unknown machine is
// machine_not_found; a read of a known or incapable machine never creates a controller entry, so repeated reads cannot
// grow the map.
func (s *Service) State(machine string) (skydivecore.State, bool, error) {
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return defaultState(), false, err
	}
	capable := s.host.SkydiveCapable(canonical)
	s.mu.Lock()
	c := s.controllers[canonical]
	s.mu.Unlock()
	if c == nil {
		return defaultState(), capable, nil
	}
	return c.Snapshot(), capable, nil
}

// SetMode applies an explicit mode change. When leaseEpoch and approvalRevision are positive they bind a new lease
// before entering autopilot.
func (s *Service) SetMode(machine string, mode skydivecore.Mode, leaseEpoch, approvalRevision int64, reason string) (skydivecore.Report, error) {
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return skydivecore.Report{State: defaultState()}, err
	}
	c := s.controller(canonical)
	if mode == skydivecore.ModeEmergencyStop {
		return c.EmergencyStop(reason), nil
	}
	if mode == skydivecore.ModeAutopilot && leaseEpoch > 0 && approvalRevision > 0 {
		if err := c.BindLease(leaseEpoch, approvalRevision); err != nil {
			return skydivecore.Report{State: c.Snapshot()}, err
		}
	}
	return c.SetMode(mode)
}

// EmergencyStop latches the stopped state, revokes the lease, cancels in-flight batches and drops queued work.
func (s *Service) EmergencyStop(machine, reason string) (skydivecore.Report, error) {
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return skydivecore.Report{State: defaultState()}, err
	}
	return s.controller(canonical).EmergencyStop(reason), nil
}

// HumanPreempted applies the native HID arbiter's physical-input preemption.
func (s *Service) HumanPreempted(machine string, humanEpoch int64) (skydivecore.Report, error) {
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return skydivecore.Report{State: defaultState()}, err
	}
	return s.controller(canonical).HumanPreempted(humanEpoch), nil
}

// ObserveComputerStatus propagates a native HID arbiter human-epoch advance from a fresh computer.status snapshot to
// the machine controller, so Autopilot downgrades even when no batch is in flight.
func (s *Service) ObserveComputerStatus(machine string, old, cur *proto.Computer) {
	if cur == nil || cur.PersonaControl == nil {
		return
	}
	var oldEpoch int64
	if old != nil && old.PersonaControl != nil {
		oldEpoch = old.PersonaControl.HumanEpoch
	}
	if cur.PersonaControl.HumanEpoch > oldEpoch {
		_, _ = s.HumanPreempted(machine, cur.PersonaControl.HumanEpoch)
	}
}

// Reset leaves a paused or stopped state on an explicit owner action.
func (s *Service) Reset(machine string) (skydivecore.State, error) {
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return defaultState(), err
	}
	return s.controller(canonical).Reset(), nil
}

// RegisterInFlight registers an in-flight control call or batch cancellation with the machine controller.
func (s *Service) RegisterInFlight(machine string, cancel func()) (func(), error) {
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return func() {}, err
	}
	return s.controller(canonical).RegisterInFlight(cancel), nil
}

// AuthorizeBatch checks that batch bindings match the active lease and that the machine is not stopped or paused.
func (s *Service) AuthorizeBatch(machine string, batch proto.ControlBatch) error {
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return err
	}
	if err := batch.Validate(); err != nil {
		return &skydivecore.Error{Code: skydivecore.CodeBatchInvalid, Message: err.Error()}
	}
	return s.controller(canonical).AuthorizeBatch(batch.LeaseEpoch, batch.ApprovalRevision)
}

// ValidateBatch enforces the static DSL, protected-app and secret-plaintext boundaries before a batch reaches the
// node. Secret fills stay on the existing zero-plaintext fill ticket and are refused here.
func ValidateBatch(app string, batch proto.ControlBatch) error {
	if err := batch.Validate(); err != nil {
		return &skydivecore.Error{Code: skydivecore.CodeBatchInvalid, Message: err.Error()}
	}
	if app != "" && (protectedapps.Is(app, app) || protectedapps.IsProtectedOrVaultApp(app, app)) {
		return &skydivecore.Error{Code: skydivecore.CodeProtectedApp, Message: "protected apps cannot receive control batches"}
	}
	for _, step := range batch.Steps {
		if stepHasSecretPlaintext(step) {
			return &skydivecore.Error{Code: skydivecore.CodeSecretPlaintext, Message: "secret references and plaintext fills are refused in ControlBatch; use the existing fill ticket"}
		}
	}
	return nil
}

func stepHasSecretPlaintext(step proto.ControlBatchStep) bool {
	for _, text := range []string{step.Query, step.Title, step.Expected} {
		if hasSecretMarker(text) {
			return true
		}
	}
	if step.Action != nil {
		if hasSecretMarker(step.Action.Text) || hasSecretMarker(step.Action.Key) {
			return true
		}
	}
	if step.Fallback != nil {
		return stepHasSecretPlaintext(*step.Fallback)
	}
	return false
}

func hasSecretMarker(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(low, "op://") || strings.Contains(low, "secret://") || strings.HasPrefix(low, "onepassword:")
}

// RunBatch authorizes and runs one ControlBatch through the host seam. On human_preempted it immediately applies the
// preemption to the state machine and returns the typed outcome; queued work is never replayed.
func (s *Service) RunBatch(ctx context.Context, machine, session, conversation, app string, batch proto.ControlBatch) (BatchOutcome, error) {
	if err := ValidateBatch(app, batch); err != nil {
		return BatchOutcome{}, err
	}
	canonical, err := s.resolveMachine(machine)
	if err != nil {
		return BatchOutcome{}, err
	}
	if err := s.controller(canonical).AuthorizeBatch(batch.LeaseEpoch, batch.ApprovalRevision); err != nil {
		return BatchOutcome{}, err
	}
	if !s.host.SkydiveCapable(canonical) {
		return BatchOutcome{}, &skydivecore.Error{Code: skydivecore.CodeSkydiveUnavail, Message: "node does not advertise persona_skydive_v1"}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done, err := s.RegisterInFlight(canonical, cancel)
	if err != nil {
		return BatchOutcome{}, err
	}
	defer done()
	defer cancel()
	if ok, reason := s.host.Facts(canonical); !ok {
		return BatchOutcome{Code: skydivecore.CodeSkydiveUnavail, Reason: reason}, errors.New(reason)
	}
	backend, failClosed, reason := s.host.Backend(canonical)
	if failClosed || backend != nodeproto.PersonaControlBackend {
		if reason == "" {
			reason = "persona_native batch backend is unavailable"
		}
		return BatchOutcome{Code: skydivecore.CodeSkydiveUnavail, Reason: reason}, errors.New(reason)
	}
	if app != "" && (protectedapps.Is(app, app) || protectedapps.IsProtectedOrVaultApp(app, app)) {
		return BatchOutcome{Code: skydivecore.CodeProtectedApp, Reason: "protected app refused"}, errors.New("protected app refused")
	}
	output, err := s.host.Batch(runCtx, canonical, session, conversation, app, batch)
	if err != nil {
		return BatchOutcome{Code: skydivecore.CodeSkydiveUnavail, Reason: err.Error()}, err
	}
	var out proto.PersonaControlResult
	if len(output) > 0 {
		_ = json.Unmarshal(output, &out)
	}
	outcome := BatchOutcome{Code: skydivecore.ErrorCode(out.Code), Reason: out.Reason, HumanEpoch: out.HumanEpoch}
	if out.Batch != nil {
		outcome.Receipt = *out.Batch
	} else {
		outcome.Receipt = proto.ControlBatchReceipt{OK: out.OK, Code: out.Code, Reason: out.Reason, Executed: out.Accepted,
			Halted: !out.OK, LeaseEpoch: out.LeaseEpoch, HumanEpoch: out.HumanEpoch, ApprovalRevision: out.ApprovalRevision, TreeRevision: out.TreeRevision}
	}
	if out.Code == string(skydivecore.CodeHumanPreempted) {
		outcome.Code = skydivecore.CodeHumanPreempted
	}
	if out.Code == string(skydivecore.CodeProtectedApp) {
		outcome.Code = skydivecore.CodeProtectedApp
	}
	if outcome.Code == skydivecore.CodeHumanPreempted {
		_, _ = s.HumanPreempted(canonical, outcome.HumanEpoch)
	}
	if outcome.Code != "" {
		return outcome, &skydivecore.Error{Code: outcome.Code, Message: outcome.Reason}
	}
	return outcome, nil
}
