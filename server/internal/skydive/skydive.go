// Package skydive holds the model-neutral co-pilot / autopilot / emergency-stop wire types shared by the hub control
// plane, the node and the voice extension.
//
//persona:layer contract
package skydive

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Mode is the named co-pilot mode a Skydive session runs in.
type Mode string

const (
	// ModeCopilot: the model may propose control batches; the owner stays in the loop.
	ModeCopilot Mode = "copilot"
	// ModeAutopilot: the model may execute approved batches within an active control lease.
	ModeAutopilot Mode = "autopilot"
	// ModeEmergencyStop: fail-closed stopped state. Active leases are revoked, in-flight work is cancelled and
	// queued instructions are dropped; only an explicit owner reset leaves it.
	ModeEmergencyStop Mode = "emergency_stop"
)

// Valid reports whether m is one of the closed set of modes.
func (m Mode) Valid() bool {
	switch m {
	case ModeCopilot, ModeAutopilot, ModeEmergencyStop:
		return true
	}
	return false
}

// ParseMode parses a wire mode value.
func ParseMode(s string) (Mode, bool) {
	m := Mode(s)
	return m, m.Valid()
}

// Phase is the running state within a mode.
type Phase string

const (
	PhaseRunning Phase = "running"
	PhasePaused  Phase = "paused"
	PhaseStopped Phase = "stopped"
)

// ErrorCode is a stable, non-secret refusal code.
type ErrorCode string

const (
	CodeInvalidMode     ErrorCode = "invalid_mode"
	CodeStopped         ErrorCode = "skydive_stopped"
	CodePaused          ErrorCode = "skydive_paused"
	CodeStaleLease      ErrorCode = "stale_lease_epoch"
	CodeStaleApproval   ErrorCode = "stale_approval_revision"
	CodeLeaseRequired   ErrorCode = "lease_required"
	CodeHumanPreempted  ErrorCode = "human_preempted"
	CodeProtectedApp    ErrorCode = "protected_app"
	CodeSecretPlaintext ErrorCode = "secret_plaintext_refused"
	CodeBatchInvalid    ErrorCode = "batch_invalid"
	CodeSkydiveUnavail  ErrorCode = "skydive_unavailable"
	CodeMachineNotFound ErrorCode = "machine_not_found"
)

// Error is a typed, fail-closed refusal from the state machine.
type Error struct {
	Code    ErrorCode
	Message string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return string(e.Code) + ": " + e.Message
	}
	return string(e.Code)
}

// State is the wire-visible snapshot of one Skydive controller. Every enum field is a named type so the wire stays
// strongly typed.
type State struct {
	Mode             Mode  `json:"mode"`
	Phase            Phase `json:"phase"`
	LeaseEpoch       int64 `json:"lease_epoch"`
	ApprovalRevision int64 `json:"approval_revision"`
	HumanEpoch       int64 `json:"human_epoch"`
	// Generation increments on every owner reset. A reset keeps the old lease epoch as a floor, so a new lease and
	// any batch bound to the previous lease or approval can never be replayed after the reset.
	Generation     int64  `json:"generation"`
	Queued         int    `json:"queued"`
	Revoked        bool   `json:"revoked_lease,omitempty"`
	HumanPreempted bool   `json:"human_preempted,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// Report is what a transition did, for callers and tests.
type Report struct {
	State         State `json:"state"`
	Cancelled     int   `json:"cancelled"`
	DroppedQueued int   `json:"dropped_queued"`
	Replayed      int   `json:"replayed"`
	Interrupted   bool  `json:"interrupted"`
}

// InterruptKind tells an interruption hook why the model turn is being interrupted.
type InterruptKind string

const (
	InterruptBargeIn       InterruptKind = "barge_in"
	InterruptHumanPreempt  InterruptKind = "human_preempted"
	InterruptEmergencyStop InterruptKind = "emergency_stop"
)

// BatchOutcome is what the host adapter reports for one ControlBatch execution.
type BatchOutcome struct {
	Receipt    proto.ControlBatchReceipt `json:"receipt"`
	Code       ErrorCode                 `json:"code,omitempty"`
	Reason     string                    `json:"reason,omitempty"`
	HumanEpoch int64                     `json:"human_epoch,omitempty"`
}

// Provider identifies which realtime provider adapter implements the Skydive interfaces.
type Provider string

const (
	ProviderRealtime Provider = "openai_realtime_ga"
	ProviderVolc     Provider = "volcengine_seed_realtime"
	ProviderGemini   Provider = "gemini_live"
	ProviderFake     Provider = "fake"
)

// VideoFormat is the closed set of screen frame encodings accepted on the video input channel.
type VideoFormat string

const (
	VideoFormatJPEG VideoFormat = "jpeg"
	VideoFormatPNG  VideoFormat = "png"
)

// Valid reports whether f is one of the closed set of video formats.
func (f VideoFormat) Valid() bool { return f == VideoFormatJPEG || f == VideoFormatPNG }

// VideoSubmitStatus is the closed set of outcomes of VideoInput.Submit.
type VideoSubmitStatus string

const (
	VideoAccepted      VideoSubmitStatus = "accepted"
	VideoDroppedOldest VideoSubmitStatus = "dropped_oldest"
	VideoRefusedSize   VideoSubmitStatus = "refused_size"
	VideoRefusedFormat VideoSubmitStatus = "refused_format"
	VideoRefusedRate   VideoSubmitStatus = "refused_rate"
)

// CallID is a provider function-call identifier.
type CallID string

// Capabilities is the explicit capability set a voice wire supports and negotiated for Skydive.
type Capabilities struct {
	Provider        Provider `json:"provider"`
	Video           bool     `json:"video"`
	FunctionCalling bool     `json:"function_calling"`
	ToolResult      bool     `json:"tool_result"`
	Interruption    bool     `json:"interruption"`
	Mode            bool     `json:"mode"`
}

// Request is what a call asks to negotiate with its voice wire.
type Request struct {
	Video           bool
	FunctionCalling bool
	ToolResult      bool
	Interruption    bool
	Mode            bool
}

// Options travels in the voice session so a wire's start frame advertises only the negotiated Skydive
// capabilities. Nil or Enabled=false keeps every start frame byte-for-byte as before.
type Options struct {
	Enabled      bool
	Mode         Mode
	Video        bool
	Capabilities Capabilities
}

// ScreenFrame is one screen frame from the app or the native overlay.
type ScreenFrame struct {
	Data   []byte
	Width  int
	Height int
	Format VideoFormat
	Seq    uint64
}

// VideoLimits bounds the screen frame channel.
type VideoLimits struct {
	MaxWidth  int
	MaxHeight int
	MaxBytes  int
	MaxFPS    int
	MinFPS    int
	Queue     int
}

// VideoWireCaps is what a wire can take on the video input channel.
type VideoWireCaps struct {
	MaxWidth  int
	MaxHeight int
	MaxBytes  int
	MaxFPS    int
	Formats   []VideoFormat
}

// VideoSubmitResult reports what Submit did with one frame.
type VideoSubmitResult struct {
	Status       VideoSubmitStatus
	DroppedFrame *ScreenFrame
	CurrentFPS   int
}

// VideoInputStats is the bounded-channel counter snapshot.
type VideoInputStats struct {
	Accepted      int
	DroppedOldest int
	RefusedSize   int
	RefusedFormat int
	RefusedRate   int
	CurrentFPS    int
	Queued        int
}

// TypedFunctionCall is the strongly typed form of a voice tool call.
type TypedFunctionCall struct {
	CallID    CallID `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// TypedToolResult is the strongly typed result sent back on a function call.
type TypedToolResult struct {
	CallID CallID `json:"call_id"`
	Name   string `json:"name,omitempty"`
	Output string `json:"output"`
	Final  bool   `json:"final"`
}

// Interruption is a barge-in, physical HID preemption or emergency stop.
type Interruption struct {
	Kind   InterruptKind
	Reason string
	At     time.Time
}
