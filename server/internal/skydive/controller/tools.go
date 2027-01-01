package controller

import (
	"encoding/json"
	"strings"

	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

// PrepareMode applies the requested mode locally before the hub round trip so
// an emergency stop cancels in-flight work and interrupts the turn immediately.
func (s *Call) PrepareMode(args string) (skydive.ModeRequest, error) {
	var in skydive.ModeArgs
	if strings.TrimSpace(args) != "" && json.Unmarshal([]byte(args), &in) != nil {
		return skydive.ModeRequest{}, &skydive.Error{Code: skydive.CodeInvalidMode, Message: "bad arguments"}
	}
	machine := strings.TrimSpace(in.MachineID())
	if machine == "" {
		return skydive.ModeRequest{}, &skydive.Error{Code: skydive.CodeInvalidMode, Message: "machine_id is required"}
	}
	if !in.Mode.Valid() {
		return skydive.ModeRequest{}, &skydive.Error{Code: skydive.CodeInvalidMode, Message: "unknown skydive mode"}
	}
	if in.Mode == skydive.ModeEmergencyStop {
		s.EmergencyStop(in.Reason)
	} else if _, err := s.SetMode(in.Mode, in.LeaseEpoch, in.ApprovalRevision); err != nil {
		return skydive.ModeRequest{}, err
	}
	return skydive.ModeRequest{Machine: machine, Mode: in.Mode, LeaseEpoch: in.LeaseEpoch, ApprovalRevision: in.ApprovalRevision, Reason: in.Reason}, nil
}

// PrepareBatch checks the tool arguments and the active lease before sending
// the original batch to the hub, which independently checks both again.
func (s *Call) PrepareBatch(args string) (string, skydive.BatchRequest, error) {
	var in skydive.ControlArgs
	if strings.TrimSpace(args) != "" && json.Unmarshal([]byte(args), &in) != nil {
		return "", skydive.BatchRequest{}, &skydive.Error{Code: skydive.CodeBatchInvalid, Message: "bad arguments"}
	}
	machine := strings.TrimSpace(in.MachineID())
	if machine == "" {
		return "", skydive.BatchRequest{}, &skydive.Error{Code: skydive.CodeBatchInvalid, Message: "machine_id is required"}
	}
	if err := ValidateBatch(in.App, in.Batch); err != nil {
		return "", skydive.BatchRequest{}, err
	}
	if err := s.AuthorizeBatch(in.Batch.LeaseEpoch, in.Batch.ApprovalRevision); err != nil {
		return "", skydive.BatchRequest{}, err
	}
	return machine, skydive.BatchRequest{Session: in.Session, Conversation: in.Conversation, App: in.App, Batch: in.Batch}, nil
}
