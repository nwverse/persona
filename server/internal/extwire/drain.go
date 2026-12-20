package extwire

import "github.com/nwverse/persona/sdk/go/wire"

// Owner lifecycle controls use the same action and result as the extension process protocol.
type ExtensionDrainRequest struct {
	Action       wire.DrainAction `json:"action,omitempty"`
	TimeoutMS    int              `json:"timeout_ms,omitempty"`
	ExtensionIDs []string         `json:"extension_ids,omitempty"`
	Reason       string           `json:"reason,omitempty"`
}

type ExtensionDrainItem struct {
	ID        string           `json:"id"`
	Supported bool             `json:"supported"`
	Result    wire.DrainResult `json:"result"`
	Error     string           `json:"error,omitempty"`
	TimedOut  bool             `json:"timed_out,omitempty"`
}

type ExtensionDrainReport struct {
	AllSafe    bool                 `json:"all_safe"`
	Drained    bool                 `json:"drained"`
	TimedOut   bool                 `json:"timed_out"`
	Extensions []ExtensionDrainItem `json:"extensions"`
}
