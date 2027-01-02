package skydive

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Capabilities is the explicit capability set a wire supports and negotiated.
type Capabilities struct {
	Provider        Provider `json:"provider"`
	Video           bool     `json:"video"`
	FunctionCalling bool     `json:"function_calling"`
	ToolResult      bool     `json:"tool_result"`
	Interruption    bool     `json:"interruption"`
	Mode            bool     `json:"mode"`
}

// Request is what a call asks to negotiate.
type Request struct {
	Video           bool
	FunctionCalling bool
	ToolResult      bool
	Interruption    bool
	Mode            bool
}

// Options travels in session so a wire's start frame advertises only the negotiated Skydive capabilities.
// Nil or Enabled=false keeps every start frame byte-for-byte as before.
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

// FunctionCall is a provider tool invocation.
type FunctionCall struct {
	CallID    CallID `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolResult is the strongly typed result sent back on a function call.
type ToolResult struct {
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

// BatchRequest is the typed request the voice extension sends to the hub's ControlBatch gate. It carries the
// ControlBatch's approval_revision, lease_epoch and tree_revision untouched and never carries secrets.
type BatchRequest struct {
	Session      string             `json:"session"`
	Conversation string             `json:"conversation,omitempty"`
	App          string             `json:"app,omitempty"`
	Batch        proto.ControlBatch `json:"batch"`
}

// ModeRequest binds a mode change to a machine and its lease.
type ModeRequest struct {
	Machine          string `json:"machine"`
	Mode             Mode   `json:"mode"`
	LeaseEpoch       int64  `json:"lease_epoch,omitempty"`
	ApprovalRevision int64  `json:"approval_revision,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// ModeResponse reports the resulting state and availability.
type ModeResponse struct {
	Report    Report `json:"report"`
	Available bool   `json:"available"`
}

// EmergencyRequest identifies the machine to stop.
type EmergencyRequest struct {
	Machine string `json:"machine"`
	Reason  string `json:"reason,omitempty"`
}

// StateResponse describes the current mode and availability.
type StateResponse struct {
	State     State `json:"state"`
	Available bool  `json:"available"`
}

// ControlArgs is skydive_control's tool arguments.
type ControlArgs struct {
	Machine      string             `json:"machine_id"`
	MachineAlt   string             `json:"machine"`
	Session      string             `json:"session_id"`
	Conversation string             `json:"conversation"`
	App          string             `json:"app"`
	Batch        proto.ControlBatch `json:"batch"`
}

// ModeArgs is skydive_mode's tool arguments.
type ModeArgs struct {
	Machine          string `json:"machine_id"`
	MachineAlt       string `json:"machine"`
	Mode             Mode   `json:"mode"`
	LeaseEpoch       int64  `json:"lease_epoch"`
	ApprovalRevision int64  `json:"approval_revision"`
	Reason           string `json:"reason"`
}

// MachineID prefers machine_id over the alternate machine field.
func (a ControlArgs) MachineID() string {
	if a.Machine != "" {
		return a.Machine
	}
	return a.MachineAlt
}

// MachineID prefers machine_id over the alternate machine field.
func (a ModeArgs) MachineID() string {
	if a.Machine != "" {
		return a.Machine
	}
	return a.MachineAlt
}
