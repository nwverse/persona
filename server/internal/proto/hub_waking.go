package proto

// Domain-neutral waking protocol constants and wire payloads for hubs that are
// starting up, waking from hibernation, or being provisioned behind a reverse
// proxy (docs/protocol/protocol.md "Error body" and "WebSocket /api/v1/ws").

// CodeHubWaking is the retryable HTTP 503 error code returned while a Persona
// hub is actively starting, waking, or provisioning and expected to become
// ready shortly.
const CodeHubWaking = "hub_waking"

// FrameTypeHubStatus is the optional pre-hello WebSocket envelope type used by
// a waking hub or upstream reverse proxy to report transient startup progress
// before the authenticated hello arrives.
const FrameTypeHubStatus = "hub_status"

// WakeStage identifies the closed set of domain-neutral stages during hub
// startup or wake-up.
type WakeStage string

const (
	WakeStageStarting     WakeStage = "starting"
	WakeStageWaking       WakeStage = "waking"
	WakeStageProvisioning WakeStage = "provisioning"
)

// Valid reports whether s is one of the standardized WakeStage values.
func (s WakeStage) Valid() bool {
	switch s {
	case WakeStageStarting, WakeStageWaking, WakeStageProvisioning:
		return true
	default:
		return false
	}
}

// HubStatusState identifies the closed set of state values carried by a
// pre-hello hub_status WebSocket frame.
type HubStatusState string

const (
	HubStatusStateWaking HubStatusState = "waking"
)

// Valid reports whether s is a known HubStatusState value.
func (s HubStatusState) Valid() bool {
	return s == HubStatusStateWaking
}

// HubStatusFrameType is the closed type tag for pre-hello hub status frames.
type HubStatusFrameType string

const (
	HubStatusFrameTypeStatus HubStatusFrameType = FrameTypeHubStatus
)

// Valid reports whether t is a known HubStatusFrameType value.
func (t HubStatusFrameType) Valid() bool {
	return t == HubStatusFrameTypeStatus
}

// WakeState describes the current hub wake stage and the suggested client retry
// delay in whole seconds.
type WakeState struct {
	Stage             WakeStage `json:"stage"`
	RetryAfterSeconds int       `json:"retry_after_seconds"`
}

// WakingResponse is the standardized HTTP 503 JSON payload emitted when a hub
// is starting up or waking from sleep.
type WakingResponse struct {
	Ready     bool      `json:"ready"`
	Message   string    `json:"error,omitempty"`
	Code      string    `json:"code"`
	Retryable bool      `json:"retryable"`
	Reason    string    `json:"reason,omitempty"`
	WakeState WakeState `json:"wake_state"`
}

// HubStatusPayload is the optional pre-hello WebSocket frame emitted while a
// hub is waking. Older clients safely ignore unknown frame types.
type HubStatusPayload struct {
	Type              HubStatusFrameType `json:"type"`
	State             HubStatusState     `json:"state"`
	Stage             WakeStage          `json:"stage"`
	RetryAfterSeconds int                `json:"retry_after_seconds"`
}
