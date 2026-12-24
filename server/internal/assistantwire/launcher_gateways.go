package assistantwire

import "time"

// A gateway several harnesses run on, as the launcher pickers and Settings read it (docs/integrations/launchers.md
// "Several harnesses on one gateway"). A client that does not know it goes on listing each launcher.

// HarnessState is whether a harness can be used on a gateway.
type HarnessState string

const (
	// HarnessReady runs.
	HarnessReady HarnessState = "ready"
	// HarnessOff could run, but the owner has not turned it on for this gateway.
	HarnessOff HarnessState = "off"
	// HarnessUnavailable can't run; Reason says why.
	HarnessUnavailable HarnessState = "unavailable"
	// HarnessUnknown: the hub can't tell now; Reason says why. Never offered as ready.
	HarnessUnknown HarnessState = "unknown"
)

// GatewayHarness is one harness of a gateway, as a picker offers it.
type GatewayHarness struct {
	Runtime string `json:"runtime"`
	// Name is what people call it.
	Name string `json:"name"`
	// Launcher is the launcher that runs it on this gateway; empty when none does.
	Launcher string       `json:"launcher,omitempty"`
	State    HarnessState `json:"state"`
	// Reason is, unless ready, why it can't be picked, in the request's language.
	Reason string `json:"reason,omitempty"`
	// Model is its default model, and Models the ids it can use (Settings only).
	Model  string   `json:"model,omitempty"`
	Models []string `json:"models,omitempty"`
	// Cells are, by GatewayModel.ID, whether it runs each model; absent when the whole row can't run.
	Cells map[GatewayModelID]HarnessCell `json:"cells,omitempty"`
}

// LauncherGatewayID names a gateway: the launcher or channel its harnesses share.
type LauncherGatewayID string

// GatewayModelID names a column of the matrix: a model id without its date, window marker or level.
type GatewayModelID string

// LauncherGateway is one gateway that several harnesses run on, so a picker shows it once with its harnesses. It only
// groups launchers the same answer lists; a client that does not know it goes on listing each launcher.
type LauncherGateway struct {
	ID        LauncherGatewayID `json:"id"`
	Name      string            `json:"name"`
	Harnesses []GatewayHarness  `json:"harnesses"`
	// Models are the matrix's columns, and UseDays how many days their Uses count.
	Models  []GatewayModel `json:"models,omitempty"`
	UseDays int            `json:"use_days,omitempty"`
	// UsesAt is when they were counted; zero: they could not be.
	UsesAt time.Time `json:"uses_at,omitzero"`
}

// GatewayModel is one column.
type GatewayModel struct {
	// ID tells columns apart; what a cell picks is its own Model.
	ID   GatewayModelID `json:"id"`
	Name string         `json:"name,omitempty"`
	// Uses are the requests Agents made with the model on every computer in the last LauncherGateway.UseDays days, whatever they
	// reached it through; nil: not known.
	Uses *int64 `json:"uses,omitempty"`
	// AAIndex is the model's Artificial Analysis Intelligence Index; nil: no figure. The hub has no source for it yet,
	// so it is always nil: a missing figure is said, never estimated.
	AAIndex *float64 `json:"aa_index,omitempty"`
}

// HarnessCell is one harness with one model.
type HarnessCell struct {
	State HarnessState `json:"state"` // ready, unavailable or unknown
	// Model is the id a pick sends to this harness.
	Model string `json:"model"`
	// Reason is, unless ready, why, in the request's language.
	Reason string `json:"reason,omitempty"`
}
